package music

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zmb3/spotify/v2"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		in       string
		src      Source
		kind, id string
	}{
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", SourceYouTube, "", ""},
		{"https://youtu.be/dQw4w9WgXcQ", SourceYouTube, "", ""},
		{"https://music.youtube.com/playlist?list=PL123", SourceYouTube, "", ""},
		{"https://soundcloud.com/artist/track", SourceSoundCloud, "", ""},
		{"https://on.soundcloud.com/abc", SourceSoundCloud, "", ""},
		{"https://open.spotify.com/track/4uLU6hMCjMI75M1A2tKUQC?si=x", SourceSpotify, "track", "4uLU6hMCjMI75M1A2tKUQC"},
		{"https://open.spotify.com/intl-de/album/1DFixLWuPkv3KT3TnV35m3", SourceSpotify, "album", "1DFixLWuPkv3KT3TnV35m3"},
		{"https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M", SourceSpotify, "playlist", "37i9dQZF1DXcBWIGoYBM5M"},
		{"spotify:track:4uLU6hMCjMI75M1A2tKUQC", SourceSpotify, "track", "4uLU6hMCjMI75M1A2tKUQC"},
		{"https://open.spotify.com/artist/xyz", SourceSpotify, "", ""},
		{"https://artist.bandcamp.com/track/x", SourceURL, "", ""},
		{"https://api-v2.soundcloud.com/tracks/1", SourceURL, "", ""}, // what playlists list
		{"https://youtube.com.evil.example/x", SourceRefused, "", ""},
		{"https://example.com/song.mp3", SourceRefused, "", ""},
		{"http://127.0.0.1:8080/", SourceRefused, "", ""},
		{"http://notbandcamp.com/", SourceRefused, "", ""},
		{"never gonna give you up", SourceSearch, "", ""},
		{"ftp://example.com/x", SourceSearch, "", ""},
	}
	for _, c := range cases {
		got := Classify(c.in)
		if got.Source != c.src || got.SpotifyKind != c.kind || got.SpotifyID != c.id {
			t.Errorf("Classify(%q) = %+v; want %s %s %s", c.in, got, c.src, c.kind, c.id)
		}
	}
}

func TestParsePosition(t *testing.T) {
	cases := map[string]int{"90": 90, "1:30": 90, "1:02:03": 3723, "0:05": 5}
	for in, want := range cases {
		got, err := parsePosition(in)
		if err != nil || int(got.Seconds()) != want {
			t.Errorf("parsePosition(%q) = %v, %v; want %ds", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "abc", "1:99", "-5", "1:2:3:4"} {
		if _, err := parsePosition(bad); err == nil {
			t.Errorf("parsePosition(%q) expected error", bad)
		}
	}
}

func TestResolveVideoInPlaylist(t *testing.T) {
	// Stand-in for yt-dlp: a link naming both a video and a playlist follows the playlist flag.
	fake := filepath.Join(t.TempDir(), "yt-dlp")
	script := `#!/bin/sh
case " $* " in
*" --no-playlist "*) echo '{"title":"A","webpage_url":"https://youtu.be/a"}' ;;
*) echo '{"_type":"playlist","entries":[{"title":"A","url":"https://youtu.be/a"},{"title":"[Private video]","url":"https://youtu.be/x"},{"title":"[Deleted video]","url":"https://youtu.be/y"},{"title":"B","url":"https://youtu.be/b"}]}' ;;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := NewResolver(fake, "", "")
	for _, c := range []struct {
		full bool
		want int
	}{{false, 1}, {true, 2}} {
		tracks, isList, err := r.Resolve(context.Background(), "https://www.youtube.com/watch?v=a&list=RDa", c.full, 1)
		if err != nil || len(tracks) != c.want || isList != c.full {
			t.Errorf("fullPlaylist=%v: got %d tracks, playlist=%v, err=%v; want %d tracks", c.full, len(tracks), isList, err, c.want)
		}
	}
}

// A channel link gives the videos in its tabs, not the tabs.
func TestResolveChannel(t *testing.T) {
	script := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
echo '{"_type":"playlist","entries":[
{"_type":"playlist","title":"Videos","webpage_url":"https://www.youtube.com/@x/videos","entries":[{"_type":"url","title":"A","url":"https://youtu.be/a"},{"_type":"url","title":"B","url":"https://youtu.be/b"}]},
{"_type":"playlist","title":"Shorts","webpage_url":"https://www.youtube.com/@x/shorts","entries":[{"_type":"url","title":"C","url":"https://youtu.be/c"}]}]}'
`), 0o755); err != nil {
		t.Fatal(err)
	}
	tracks, isList, err := (&Resolver{ytdlp: script}).Resolve(context.Background(), "https://www.youtube.com/@x", false, 1)
	if err != nil || !isList || len(tracks) != 3 || tracks[0].Title != "A" || tracks[2].Title != "C" {
		t.Errorf("channel = %v, %v, %v", tracks, isList, err)
	}
}

func TestSpotifyPlaylistNotShared(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"status":%d,"message":"Resource not found"}}`, status)
	}))
	defer srv.Close()
	r := &Resolver{spotify: spotify.New(srv.Client(), spotify.WithBaseURL(srv.URL+"/"))}
	for _, c := range []struct {
		status int
		want   string
	}{{404, "Private playlists"}, {403, "Private playlists"}, {500, "couldn't load that from Spotify: Resource not found"}} {
		status = c.status
		_, _, err := r.Resolve(t.Context(), "https://open.spotify.com/playlist/abc", false, 1)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%d: %v, want %q", c.status, err, c.want)
		}
	}
}

// The texts are what yt-dlp really says.
func TestPlainReason(t *testing.T) {
	for in, want := range map[string]string{
		"ERROR: [youtube] aaaaaaaaaaa: This video is unavailable":                                           "This video is unavailable",
		"yt-dlp: ERROR: [twitch:stream] monstercat: The channel is not currently live":                      "The channel is not currently live",
		"ERROR: [youtube] x: Sign in to confirm your age. Use --cookies-from-browser or --cookies":          "that's only available to people who are signed in there",
		"ERROR: [youtube] x: Sign in to confirm you’re not a bot. Use --cookies-from-browser":               "YouTube is refusing my connection right now. Try again later",
		"ERROR: [Bandcamp] none: Unable to download webpage: HTTP Error 404: Not Found (caused by <…>":      "there's nothing at that link",
		"ERROR: [youtube:tab] PLx: Unable to download API page: HTTP Error 400: Bad Request (caused by <…>": "Unable to download API page: HTTP Error 400: Bad Request",
		"ERROR: [vimeo] 1: Got HTTP Error 403; please report this issue on  https://github.com/":            "Got HTTP Error 403",
		"yt-dlp: ERROR: unable to download video data: HTTP Error 403: Forbidden":                           "unable to download video data: HTTP Error 403: Forbidden",
		"no audio was produced": "no audio was produced",
	} {
		if got := plainReason(in); got != want {
			t.Errorf("plainReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlowLookup(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := (&Resolver{ytdlp: fake}).Resolve(ctx, "x", false, 1); err == nil || !strings.Contains(err.Error(), "took too long") {
		t.Errorf("a slow lookup gives %v", err)
	}
}
