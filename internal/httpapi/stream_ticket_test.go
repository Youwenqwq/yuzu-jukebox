package httpapi

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

func TestTrackStreamTicketIssuesValidTicketAndStreamsFile(t *testing.T) {
	f := setupMediaEndpoints(t)

	// Unauthenticated request should fail with 401.
	status, _ := cacheEndpointRequest(t, f, http.MethodPost, "/api/v1/stream-tickets", "", `{"track_ref":"local:demo"}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", status)
	}

	// Missing track_ref should fail with 400.
	status, _ = cacheEndpointRequest(t, f, http.MethodPost, "/api/v1/stream-tickets", f.readerTok, `{}`)
	if status != http.StatusBadRequest {
		t.Fatalf("empty track_ref status = %d, want 400", status)
	}

	// Unknown provider should fail with 400.
	status, _ = cacheEndpointRequest(t, f, http.MethodPost, "/api/v1/stream-tickets", f.readerTok, `{"track_ref":"unknown:123"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("unknown provider status = %d, want 400", status)
	}

	// Create a local media file so Resolve and /stream/v1/{ref} can serve it.
	payload := []byte("fake-mp3-audio-bytes")
	filePath := filepath.Join(f.mediaDir, "demo.mp3")
	if err := os.WriteFile(filePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddMediaFile(context.Background(), store.MediaFile{
		ID:         "demo",
		Filename:   "demo.mp3",
		Title:      "Demo Track",
		Artist:     "Demo Artist",
		DurationMs: 123000,
		SizeBytes:  int64(len(payload)),
		UploadedBy: "admin",
		CreatedAt:  time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}

	status, body := cacheEndpointRequest(t, f, http.MethodPost, "/api/v1/stream-tickets", f.readerTok, `{"track_ref":"local:demo"}`)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %v", status, body)
	}
	if got := body["track_ref"]; got != "local:demo" {
		t.Fatalf("track_ref = %v, want local:demo", got)
	}
	if got := body["format"]; got != "mp3" {
		t.Fatalf("format = %v, want mp3", got)
	}
	streamURL, _ := body["stream_url"].(string)
	if !strings.HasPrefix(streamURL, "/stream/v1/local:demo?ticket=") {
		t.Fatalf("stream_url = %q, unexpected format", streamURL)
	}

	// Verify the issued ticket actually unlocks /stream/v1/{ref}.
	resp, err := http.Get(f.srv.URL + streamURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", resp.StatusCode)
	}
	gotBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != string(payload) {
		t.Fatalf("stream body = %q, want %q", string(gotBytes), string(payload))
	}
}
