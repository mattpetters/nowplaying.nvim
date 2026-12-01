package spotify

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mpetters/nowplaying/internal/proto"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func restoreSpotifyTestHooks(t *testing.T) {
	t.Helper()
	oldRunOsa := runOsa
	oldProcessRunning := processRunning
	t.Cleanup(func() {
		runOsa = oldRunOsa
		processRunning = oldProcessRunning
	})
}

func newTestProvider(rt roundTripFunc) *Provider {
	tokens := &tokenStore{
		tokens: &tokenData{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		},
	}
	return &Provider{
		pollInterval: time.Second,
		tokens:       tokens,
		api: &apiClient{
			tokens:   tokens,
			clientID: defaultClientID,
			http:     &http.Client{Transport: rt},
		},
		auth: newAuthFlow(defaultClientID, tokens),
	}
}

func TestPollUsesSpotifyAPIWithoutLaunchingDesktopApp(t *testing.T) {
	restoreSpotifyTestHooks(t)

	runOsa = func(string) (string, error) {
		t.Fatal("poll should not call osascript when the API succeeds")
		return "", nil
	}
	processRunning = func(context.Context, string) bool {
		t.Fatal("poll should not check the desktop process when the API succeeds")
		return false
	}

	p := newTestProvider(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.Path != "/v1/me/player" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(`{
				"is_playing": true,
				"progress_ms": 42000,
				"device": { "volume_percent": 66 },
				"item": {
					"id": "track-id",
					"uri": "spotify:track:track-id",
					"name": "Track Name",
					"duration_ms": 180000,
					"artists": [{ "name": "Artist One" }, { "name": "Artist Two" }],
					"album": {
						"name": "Album Name",
						"images": [{ "url": "https://example.test/art.jpg" }]
					}
				}
			}`)),
			Header: make(http.Header),
		}, nil
	})

	obs, err := p.poll()
	if err != nil {
		t.Fatalf("poll returned error: %v", err)
	}
	if obs.Status != proto.StatusPlaying {
		t.Fatalf("status = %q, want %q", obs.Status, proto.StatusPlaying)
	}
	if obs.Track == nil || obs.Track.ID != "track-id" {
		t.Fatalf("track = %#v, want track-id", obs.Track)
	}
	if obs.Track.Artist != "Artist One, Artist Two" {
		t.Fatalf("artist = %q", obs.Track.Artist)
	}
	if obs.PositionMS != 42000 || obs.Volume != 66 {
		t.Fatalf("position/volume = %d/%d", obs.PositionMS, obs.Volume)
	}
}

func TestPollWithoutAuthDoesNotLaunchSpotifyWhenDesktopAppIsClosed(t *testing.T) {
	restoreSpotifyTestHooks(t)

	calledOsa := false
	runOsa = func(string) (string, error) {
		calledOsa = true
		return "", nil
	}
	processRunning = func(context.Context, string) bool {
		return false
	}

	p := &Provider{
		pollInterval: time.Second,
		tokens:       &tokenStore{},
		api:          newAPIClient(&tokenStore{}, defaultClientID),
	}

	obs, err := p.poll()
	if err != nil {
		t.Fatalf("poll returned error: %v", err)
	}
	if calledOsa {
		t.Fatal("poll called osascript even though Spotify is not running")
	}
	if obs.Status != proto.StatusStopped {
		t.Fatalf("status = %q, want %q", obs.Status, proto.StatusStopped)
	}
}

func TestPlayUsesSpotifyAPIWithoutLaunchingDesktopApp(t *testing.T) {
	restoreSpotifyTestHooks(t)

	runOsa = func(string) (string, error) {
		t.Fatal("play should not call osascript when the API succeeds")
		return "", nil
	}
	processRunning = func(context.Context, string) bool {
		t.Fatal("play should not check the desktop process when the API succeeds")
		return false
	}

	p := newTestProvider(func(req *http.Request) (*http.Response, error) {
		if req.Method != "PUT" || req.URL.Path != "/v1/me/player/play" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusNoContent,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     make(http.Header),
		}, nil
	})

	if err := p.Play(context.Background()); err != nil {
		t.Fatalf("Play returned error: %v", err)
	}
}
