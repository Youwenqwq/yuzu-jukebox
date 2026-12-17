package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/lyrics"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

func (e *env) uploadWAV(adminToken, filename, title, artist string, secs int) string {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		e.t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(makeWAV(secs)); err != nil {
		e.t.Fatalf("Write wav: %v", err)
	}
	_ = mw.WriteField("title", title)
	_ = mw.WriteField("artist", artist)
	if err := mw.Close(); err != nil {
		e.t.Fatalf("Close multipart: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/media/upload", &buf)
	if err != nil {
		e.t.Fatalf("NewRequest upload: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("upload: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		e.t.Fatalf("upload status %d: %s", resp.StatusCode, b)
	}
	var out struct {
		Track struct {
			Ref string `json:"track_ref"`
		} `json:"track"`
	}
	decode(e.t, resp, &out)
	if out.Track.Ref == "" {
		e.t.Fatal("empty uploaded track_ref")
	}
	return out.Track.Ref
}

func (e *env) doJSON(method, token, path string, body any) *http.Response {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, r)
	if err != nil {
		e.t.Fatalf("NewRequest %s %s: %v", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func waitPlaybackTrack(t *testing.T, c *wsClient, wantRef string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m := c.read(deadline)
		if m.Type != "playback.changed" {
			continue
		}
		var pb struct {
			Current *struct {
				TrackRef string `json:"track_ref"`
			} `json:"current"`
		}
		if err := json.Unmarshal(m.Data, &pb); err != nil {
			t.Fatalf("unmarshal playback.changed: %v", err)
		}
		if pb.Current != nil && pb.Current.TrackRef == wantRef {
			return
		}
	}
	t.Fatalf("timeout waiting for playback.changed track_ref=%s", wantRef)
}

func TestLyricsEndToEndBroadcastAndPrewarm(t *testing.T) {
	e := newEnv(t)

	_, adminToken := e.guestAuth("admin", "admin123")
	_, reqToken := e.guestAuth("requester", "")

	// 创建两个隔离房间
	for _, r := range []map[string]any{
		{"id": "room-a", "name": "Room A"},
		{"id": "room-b", "name": "Room B"},
	} {
		resp := e.post(adminToken, "/api/v1/rooms", r)
		if resp.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			t.Fatalf("create room %v status %d: %s", r["id"], resp.StatusCode, b)
		}
		resp.Body.Close()
	}

	// 上传两首本地音频（local 属于非原生 LyricsProvider）
	trackA := e.uploadWAV(adminToken, "song-a.wav", "Song Alpha", "Artist A", 30)
	trackB := e.uploadWAV(adminToken, "song-b.wav", "Song Beta", "Artist B", 30)

	// 两个 WS 客户端分别加入 room-a 与 room-b
	wsA := e.dialWS()
	wsA.send("auth", "a1", map[string]any{"session_token": reqToken})
	wsA.waitFor("auth.ok")
	wsA.send("room.join", "j1", map[string]any{"room_id": "room-a"})
	wsA.waitFor("room.joined")

	wsB := e.dialWS()
	wsB.send("auth", "a2", map[string]any{"session_token": reqToken})
	wsB.waitFor("auth.ok")
	wsB.send("room.join", "j2", map[string]any{"room_id": "room-b"})
	wsB.waitFor("room.joined")

	// 分别点播 trackA（room-a）与 trackB（room-b），等待两房间进入播放状态
	resp := e.post(reqToken, "/api/v1/rooms/room-a/queue", map[string]any{"track_ref": trackA})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("queue trackA status %d: %s", resp.StatusCode, b)
	}
	resp.Body.Close()
	waitPlaybackTrack(t, wsA, trackA)

	resp = e.post(reqToken, "/api/v1/rooms/room-b/queue", map[string]any{"track_ref": trackB})
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("queue trackB status %d: %s", resp.StatusCode, b)
	}
	resp.Body.Close()
	waitPlaybackTrack(t, wsB, trackB)

	// 验证房间播放切歌自动触发了异步歌词预热（app.New 接线 lyricsSvc -> room.Manager）：
	// 由于测试环境未启用 NCM/QQ，预热会将 trackA 写入 track_lyrics 表（mode=miss）。
	deadline := time.Now().Add(3 * time.Second)
	var prewarmed bool
	for time.Now().Before(deadline) {
		m, err := e.a.Store.GetLyricsMapping(context.Background(), trackA)
		if err == nil && m.Mode == store.LyricsModeMiss {
			prewarmed = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !prewarmed {
		t.Fatalf("expected room playback to asynchronously prewarm lyrics mapping for %s", trackA)
	}

	// 1. PUT /api/v1/lyrics 修改 trackA 为自定义歌词 → room-a 收到 lyrics.changed，room-b 不收到
	putResp := e.doJSON(http.MethodPut, reqToken, "/api/v1/lyrics", map[string]any{
		"track_ref": trackA,
		"mode":      "custom",
		"lrc":       "[00:01.00]端到端自定义歌词",
		"tlrc":      "[00:01.00]End to end custom lyrics",
	})
	if putResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(putResp.Body)
		putResp.Body.Close()
		t.Fatalf("PUT /api/v1/lyrics status %d: %s", putResp.StatusCode, b)
	}
	var putOut lyrics.Result
	decode(t, putResp, &putOut)
	if putOut.Meta.Source != store.LyricsModeCustom || putOut.Meta.UpdatedAt <= 0 {
		t.Fatalf("unexpected PUT result: %+v", putOut)
	}

	msg := wsA.waitFor("lyrics.changed")
	if msg.Ref != "" {
		t.Fatalf("broadcast lyrics.changed should have empty ref, got %q", msg.Ref)
	}
	var ev struct {
		TrackRef  string `json:"track_ref"`
		UpdatedAt int64  `json:"updated_at"`
	}
	if err := json.Unmarshal(msg.Data, &ev); err != nil {
		t.Fatalf("unmarshal lyrics.changed: %v", err)
	}
	if ev.TrackRef != trackA || ev.UpdatedAt != putOut.Meta.UpdatedAt {
		t.Fatalf("lyrics.changed payload = %+v, want track_ref=%s updated_at=%d", ev, trackA, putOut.Meta.UpdatedAt)
	}

	// GET /api/v1/lyrics 读回确认一致
	getResp := e.get(reqToken, "/api/v1/lyrics?track_ref="+url.QueryEscape(trackA))
	if getResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(getResp.Body)
		getResp.Body.Close()
		t.Fatalf("GET /api/v1/lyrics status %d: %s", getResp.StatusCode, b)
	}
	var getOut lyrics.Result
	decode(t, getResp, &getOut)
	if getOut.Meta.Source != store.LyricsModeCustom || getOut.LRC != "[00:01.00]端到端自定义歌词" {
		t.Fatalf("unexpected GET result: %+v", getOut)
	}

	// 2. DELETE /api/v1/lyrics → room-a 再次收到 lyrics.changed
	delResp := e.doJSON(http.MethodDelete, reqToken, "/api/v1/lyrics?track_ref="+url.QueryEscape(trackA), nil)
	if delResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(delResp.Body)
		delResp.Body.Close()
		t.Fatalf("DELETE /api/v1/lyrics status %d: %s", delResp.StatusCode, b)
	}
	delResp.Body.Close()

	msg2 := wsA.waitFor("lyrics.changed")
	ev = struct {
		TrackRef  string `json:"track_ref"`
		UpdatedAt int64  `json:"updated_at"`
	}{}
	if err := json.Unmarshal(msg2.Data, &ev); err != nil {
		t.Fatalf("unmarshal second lyrics.changed: %v", err)
	}
	if ev.TrackRef != trackA || ev.UpdatedAt <= 0 {
		t.Fatalf("second lyrics.changed payload = %+v, want track_ref=%s", ev, trackA)
	}

	// 3. 验证 room-b（播放 trackB）全程未收到任何 lyrics.changed 广播
	time.Sleep(80 * time.Millisecond)
	wsB.send("ping", "ping-b", map[string]any{"client_time": time.Now().UnixMilli()})
	wsB.waitFor("pong")
	for _, m := range wsB.seen {
		if m.Type == "lyrics.changed" {
			t.Fatalf("room-b unexpectedly received lyrics.changed: %s", string(m.Data))
		}
	}
}
