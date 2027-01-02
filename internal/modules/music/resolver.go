package music

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
	"github.com/zmb3/spotify/v2"
	spotifyauth "github.com/zmb3/spotify/v2/auth"
	"golang.org/x/oauth2/clientcredentials"
)

const maxPlaylistTracks = 200

type Source string

const (
	SourceYouTube    Source = "youtube"
	SourceSoundCloud Source = "soundcloud"
	SourceSpotify    Source = "spotify"
	SourceSearch     Source = "search"
	SourceURL        Source = "url" // another site in linkHosts
	SourceRefused    Source = ""    // a link to anywhere else
)

// Track is a queue entry. Playable is what yt-dlp is given at play time:
// a page URL, or "ytsearch1:<query>" for search/Spotify tracks (resolved lazily so
// a 100-track Spotify playlist doesn't trigger 100 searches up front).
type Track struct {
	ID        uint64 // set while queued (unique per entry), or the row ID when read from a playlist
	Title     string
	URL       string // link shown to users
	Playable  string
	Duration  time.Duration
	Live      bool
	Source    Source
	Requester snowflake.ID
}

type Classified struct {
	Source Source
	// For Spotify: kind is track | album | playlist and ID the Spotify ID.
	SpotifyKind string
	SpotifyID   string
}

// linkHosts are the other sites (and their subdomains) links may point to. yt-dlp would fetch any address,
// which would let members reach web pages and devices on the bot's own network.
var linkHosts = []string{"bandcamp.com", "mixcloud.com", "soundcloud.com", "twitch.tv", "vimeo.com", "youtube.com"}

var spotifyURI = regexp.MustCompile(`^spotify:(track|album|playlist):([A-Za-z0-9]+)$`)

// Classify determines where the user's input comes from.
func Classify(input string) Classified {
	input = strings.TrimSpace(input)
	if m := spotifyURI.FindStringSubmatch(input); m != nil {
		return Classified{Source: SourceSpotify, SpotifyKind: m[1], SpotifyID: m[2]}
	}
	u, err := url.Parse(input)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Classified{Source: SourceSearch}
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	switch host {
	case "youtube.com", "m.youtube.com", "music.youtube.com", "youtu.be":
		return Classified{Source: SourceYouTube}
	case "soundcloud.com", "m.soundcloud.com", "on.soundcloud.com":
		return Classified{Source: SourceSoundCloud}
	case "open.spotify.com":
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		// Paths may be localized: /intl-de/track/<id>
		if len(parts) > 0 && strings.HasPrefix(parts[0], "intl-") {
			parts = parts[1:]
		}
		if len(parts) >= 2 && (parts[0] == "track" || parts[0] == "album" || parts[0] == "playlist") {
			return Classified{Source: SourceSpotify, SpotifyKind: parts[0], SpotifyID: parts[1]}
		}
		return Classified{Source: SourceSpotify}
	}
	for _, h := range linkHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return Classified{Source: SourceURL}
		}
	}
	return Classified{Source: SourceRefused}
}

type Resolver struct {
	ytdlp   string
	spotify *spotify.Client // nil when not configured
	infos   infoCache
}

func NewResolver(ytdlp, spotifyID, spotifySecret string) *Resolver {
	r := &Resolver{ytdlp: ytdlp}
	if spotifyID != "" && spotifySecret != "" {
		cfg := &clientcredentials.Config{ClientID: spotifyID, ClientSecret: spotifySecret, TokenURL: spotifyauth.TokenURL}
		// The oauth2 client refreshes the app token automatically.
		r.spotify = spotify.New(cfg.Client(context.Background()))
	}
	return r
}

// Resolve turns user input into one or more tracks. The bool reports whether it was a playlist/album.
// A link to a video inside a playlist or mix (watch?v=…&list=…) gives only that video unless
// fullPlaylist is set. Links to a playlist itself always give every track.
func (r *Resolver) Resolve(ctx context.Context, input string, fullPlaylist bool, requester snowflake.ID) ([]Track, bool, error) {
	input = strings.TrimSpace(input)
	c := Classify(input)
	var (
		tracks   []Track
		playlist bool
		err      error
	)
	switch c.Source {
	case SourceRefused:
		err = errors.New("links from that site aren't supported. Use YouTube, SoundCloud, Spotify, Bandcamp, Mixcloud, Twitch or Vimeo")
	case SourceSpotify:
		tracks, playlist, err = r.resolveSpotify(ctx, c)
	case SourceSearch:
		tracks, err = r.ytdlpInfo(ctx, "ytsearch1:"+input, SourceSearch, false)
		if err == nil && len(tracks) == 0 {
			err = errors.New("no results")
		}
		if len(tracks) > 1 {
			tracks = tracks[:1]
		}
	default:
		tracks, err = r.ytdlpInfo(ctx, input, c.Source, fullPlaylist)
		playlist = len(tracks) > 1
	}
	if err == nil && len(tracks) == 0 { // such as an empty or private playlist
		err = errors.New("nothing playable found there")
	}
	if err != nil {
		return nil, false, err
	}
	for i := range tracks {
		tracks[i].Requester = requester
	}
	return tracks, playlist, nil
}

// ytdlpEntry covers the fields we use from `yt-dlp -J` (single video or flat playlist).
type ytdlpEntry struct {
	Type       string       `json:"_type"`
	Title      string       `json:"title"`
	URL        string       `json:"url"`
	WebpageURL string       `json:"webpage_url"`
	Duration   float64      `json:"duration"`
	IEKey      string       `json:"ie_key"`
	LiveStatus string       `json:"live_status"`
	Entries    []ytdlpEntry `json:"entries"`
}

func (r *Resolver) ytdlpInfo(ctx context.Context, target string, src Source, fullPlaylist bool) ([]Track, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	playlistFlag := "--no-playlist" // only affects links that name both a video and a playlist
	if fullPlaylist {
		playlistFlag = "--yes-playlist"
	}
	cmd := ytdlpCommand(ctx, r.ytdlp, "-J", "--flat-playlist", playlistFlag, "--no-warnings",
		"--playlist-end", fmt.Sprint(maxPlaylistTracks), "--", target)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var execErr *exec.Error
		if errors.As(err, &execErr) {
			return nil, fmt.Errorf("yt-dlp is not installed or not on PATH")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("that took too long to look up. Try a link to a single song or a shorter list")
		}
		return nil, fmt.Errorf("couldn't load that: %s", plainReason(orDefault(lastLine(stderr.String()), err.Error())))
	}
	var info ytdlpEntry
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("parse yt-dlp output: %w", err)
	}
	toTrack := func(e ytdlpEntry) (Track, bool) {
		link := e.WebpageURL
		if link == "" {
			link = e.URL
		}
		if link == "" {
			return Track{}, false
		}
		// Flat YouTube entries sometimes carry only the video ID.
		if !strings.HasPrefix(link, "http") && e.IEKey == "Youtube" {
			link = "https://www.youtube.com/watch?v=" + link
		}
		s := src
		if s == SourceSearch {
			s = SourceYouTube
		}
		return Track{Title: orDefault(e.Title, link), URL: link, Playable: link,
			Duration: time.Duration(e.Duration * float64(time.Second)), Live: e.LiveStatus == "is_live", Source: s}, true
	}
	if info.Type == "playlist" || len(info.Entries) > 0 {
		var tracks []Track
		var add func([]ytdlpEntry)
		add = func(entries []ytdlpEntry) {
			for _, e := range entries {
				if e.Title == "[Private video]" || e.Title == "[Deleted video]" { // YouTube keeps them in playlists
					continue
				}
				if e.Type == "playlist" { // a channel is a list of lists: its videos, shorts and streams
					add(e.Entries)
				} else if t, ok := toTrack(e); ok {
					tracks = append(tracks, t)
				}
			}
		}
		add(info.Entries)
		return capTracks(tracks), nil
	}
	if t, ok := toTrack(info); ok {
		r.infos.put(t.Playable, out) // it probably plays next
		return []Track{t}, nil
	}
	return nil, errors.New("nothing playable found")
}

func (r *Resolver) resolveSpotify(ctx context.Context, c Classified) ([]Track, bool, error) {
	if r.spotify == nil {
		return nil, false, errors.New("Spotify links need SPOTIFY_CLIENT_ID and SPOTIFY_CLIENT_SECRET to be configured") //nolint:staticcheck // Spotify is a name
	}
	if c.SpotifyID == "" {
		return nil, false, errors.New("only Spotify track, album and playlist links are supported")
	}
	id := spotify.ID(c.SpotifyID)
	switch c.SpotifyKind {
	case "track":
		t, err := r.spotify.GetTrack(ctx, id)
		if err != nil {
			return nil, false, spotifyError(err)
		}
		return []Track{spotifyTrack(t.SimpleTrack)}, false, nil
	case "album":
		var tracks []Track
		page, err := r.spotify.GetAlbumTracks(ctx, id, spotify.Limit(50))
		for err == nil {
			for _, t := range page.Tracks {
				tracks = append(tracks, spotifyTrack(t))
			}
			if len(tracks) >= maxPlaylistTracks {
				break
			}
			if err = r.spotify.NextPage(ctx, page); errors.Is(err, spotify.ErrNoMorePages) {
				err = nil
				break
			}
		}
		if err != nil {
			return nil, false, spotifyError(err)
		}
		return capTracks(tracks), true, nil
	case "playlist":
		var tracks []Track
		page, err := r.spotify.GetPlaylistItems(ctx, id, spotify.Limit(100))
		for err == nil {
			for _, item := range page.Items {
				if item.Track.Track != nil { // skip podcast episodes / unavailable tracks
					tracks = append(tracks, spotifyTrack(item.Track.Track.SimpleTrack))
				}
			}
			if len(tracks) >= maxPlaylistTracks {
				break
			}
			if err = r.spotify.NextPage(ctx, page); errors.Is(err, spotify.ErrNoMorePages) {
				err = nil
				break
			}
		}
		if err != nil {
			return nil, false, spotifyError(err)
		}
		return capTracks(tracks), true, nil
	}
	return nil, false, errors.New("unsupported Spotify link")
}

func spotifyError(err error) error {
	var e spotify.Error
	if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusForbidden) {
		return errors.New("Spotify won't share that link with bots. Private playlists and ones made by Spotify can't be loaded") //nolint:staticcheck // Spotify is a name
	}
	return fmt.Errorf("couldn't load that from Spotify: %w", err)
}

// spotifyTrack maps Spotify metadata to a lazily-searched YouTube track.
func spotifyTrack(t spotify.SimpleTrack) Track {
	artists := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		artists = append(artists, a.Name)
	}
	title := strings.Join(artists, ", ") + " - " + t.Name
	link := t.ExternalURLs["spotify"]
	return Track{
		Title:    title,
		URL:      link,
		Playable: "ytsearch1:" + title + " audio",
		Duration: time.Duration(t.Duration) * time.Millisecond,
		Source:   SourceSpotify,
	}
}

func capTracks(t []Track) []Track {
	if len(t) > maxPlaylistTracks {
		return t[:maxPlaylistTracks]
	}
	return t
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
