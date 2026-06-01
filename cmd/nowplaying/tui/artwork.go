package tui

import (
	"context"
	"encoding/json"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mpetters/nowplaying/internal/artwork/asciiart"
	"github.com/mpetters/nowplaying/internal/artwork/filter"
	"github.com/mpetters/nowplaying/internal/ipc"
	"github.com/mpetters/nowplaying/internal/proto"
)

type artMode int

const (
	artModeOff    artMode = iota
	artModeAlbum          // album cover art
	artModeArtist         // artist profile image
)

func (m artMode) next() artMode {
	return (m + 1) % 3
}

func (m artMode) label() string {
	switch m {
	case artModeAlbum:
		return "album"
	case artModeArtist:
		return "artist"
	default:
		return "off"
	}
}

type artworkView struct {
	mode       artMode // desired display mode
	loadedMode artMode // mode of currently loaded frames
	frames     []asciiart.Frame
	frameIdx   int
	trackID    string
	artist     string
	tickCount  int
}

func newArtworkView() *artworkView {
	return &artworkView{}
}

func (a *artworkView) tick() {
	if len(a.frames) <= 1 {
		return
	}
	a.tickCount++
	if a.tickCount%2 == 0 {
		a.frameIdx = (a.frameIdx + 1) % len(a.frames)
	}
}

func (a *artworkView) hasFrames() bool {
	return a.mode != artModeOff && len(a.frames) > 0
}

func (a *artworkView) setFrames(trackID, artist string, mode artMode, frames []asciiart.Frame) {
	a.trackID = trackID
	a.artist = artist
	a.loadedMode = mode
	a.frames = frames
	a.frameIdx = 0
	a.tickCount = 0
}

func (a *artworkView) needsLoad(trackID, artist string, mode artMode) bool {
	if mode == artModeOff {
		return false
	}
	if mode != a.loadedMode {
		return true
	}
	if mode == artModeAlbum {
		return trackID != "" && trackID != a.trackID
	}
	return artist != "" && artist != a.artist
}

func (a *artworkView) invalidate() {
	a.trackID = ""
	a.artist = ""
	a.loadedMode = artModeOff
	a.frames = nil
	a.frameIdx = 0
}

func (a *artworkView) render() string {
	if len(a.frames) == 0 {
		return ""
	}
	idx := a.frameIdx % len(a.frames)
	return strings.Join(a.frames[idx].Grid, "\n")
}

// --- messages ---

type artworkLoadedMsg struct {
	trackID string
	artist  string
	mode    artMode
	frames  []asciiart.Frame
}

type artistImageURLMsg struct {
	artist  string
	trackID string
	url     string
}

// --- commands ---

func loadArtworkCmd(artURL, trackID, artist string, mode artMode, w, h int, filters filter.Pipeline) tea.Cmd {
	return func() tea.Msg {
		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Get(artURL)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()

		if resp.StatusCode != 200 {
			return nil
		}

		img, _, err := image.Decode(resp.Body)
		if err != nil {
			return nil
		}

		if len(filters) > 0 {
			img = filters.Apply(img)
		}

		cfg := asciiart.DefaultConfig(w, h)
		cfg.Braille = true
		cfg.BrailleThreshold = 100
		cfg.Motion = asciiart.MotionBreath
		frames := asciiart.Animate(img, cfg)

		return artworkLoadedMsg{trackID: trackID, artist: artist, mode: mode, frames: frames}
	}
}

func fetchArtistImageURLCmd(c *ipc.ConnClient, artist, trackID string) tea.Cmd {
	if c == nil {
		return nil
	}
	return func() tea.Msg {
		raw, err := c.Call(context.Background(), proto.MethodArtistImage, proto.ArtistImageParams{
			TrackID: trackID,
		})
		if err != nil {
			return nil
		}
		var result proto.ArtistImageResult
		if err := json.Unmarshal(raw, &result); err != nil || result.URL == "" {
			return nil
		}
		return artistImageURLMsg{artist: artist, trackID: trackID, url: result.URL}
	}
}
