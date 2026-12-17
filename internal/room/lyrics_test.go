package room

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/auth"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

type fakeLyricsPrewarmer struct {
	mu      sync.Mutex
	tracks  []provider.Track
	ch      chan provider.Track
	blockCh <-chan struct{}
}

func newFakeLyricsPrewarmer() *fakeLyricsPrewarmer {
	return &fakeLyricsPrewarmer{ch: make(chan provider.Track, 16)}
}

func (f *fakeLyricsPrewarmer) Prewarm(ctx context.Context, track provider.Track) {
	if f.blockCh != nil {
		select {
		case <-f.blockCh:
		case <-ctx.Done():
			return
		}
	}
	f.mu.Lock()
	f.tracks = append(f.tracks, track)
	f.mu.Unlock()
	select {
	case f.ch <- track:
	default:
	}
}

func (f *fakeLyricsPrewarmer) waitTrack(t *testing.T, wantRef string) provider.Track {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case tr := <-f.ch:
			if tr.Ref.String() == wantRef {
				return tr
			}
		case <-deadline:
			t.Fatalf("timed out waiting for Prewarm(%s)", wantRef)
		}
	}
}

type fakeClientConn struct {
	id        string
	identity  auth.Identity
	interests RoomInterest

	mu   sync.Mutex
	msgs []map[string]any
	ch   chan map[string]any
}

func newFakeClientConn(id string, interests RoomInterest) *fakeClientConn {
	return &fakeClientConn{
		id:        id,
		identity:  auth.Identity{ID: id, Name: id, Kind: "guest", Roles: []string{auth.RoleListener, auth.RoleRequester}},
		interests: interests,
		ch:        make(chan map[string]any, 32),
	}
}

func (c *fakeClientConn) ID() string              { return c.id }
func (c *fakeClientConn) Identity() auth.Identity { return c.identity }
func (c *fakeClientConn) Interests() RoomInterest { return c.interests }
func (c *fakeClientConn) Send(msg any) {
	m, ok := msg.(map[string]any)
	if !ok {
		return
	}
	c.mu.Lock()
	c.msgs = append(c.msgs, m)
	c.mu.Unlock()
	select {
	case c.ch <- m:
	default:
	}
}

func (c *fakeClientConn) waitType(t *testing.T, typ string) map[string]any {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case m := <-c.ch:
			if m["type"] == typ {
				return m
			}
		case <-deadline:
			t.Fatalf("client %s: timed out waiting for %q", c.id, typ)
		}
	}
}

func (c *fakeClientConn) assertNoType(t *testing.T, typ string, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case m := <-c.ch:
			if m["type"] == typ {
				t.Fatalf("client %s: unexpectedly received %q: %+v", c.id, typ, m)
			}
		case <-deadline:
			return
		}
	}
}

func TestRoomLyricsPrewarmOnStartAndNextTrack(t *testing.T) {
	r, _ := newTestRoom(t, "")
	prewarmer := newFakeLyricsPrewarmer()
	r.SetLyricsPrewarmer(prewarmer)

	// 1. 首曲入队自动开播 → startTrack 触发预热
	e1 := EntryFromTrack(provider.Track{
		Ref:        "bili:BV1track1",
		Title:      "【MV】周杰伦 - 晴天",
		Artist:     "UP主A",
		DurationMs: 269000,
	}, guest.ID)
	if err := r.AddFor(guest, e1); err != nil {
		t.Fatalf("AddFor e1: %v", err)
	}
	got1 := prewarmer.waitTrack(t, "bili:BV1track1")
	if got1.Title != e1.Title || got1.Artist != e1.Artist || got1.DurationMs != e1.DurationMs {
		t.Fatalf("prewarmed track metadata mismatch: got %+v", got1)
	}

	// 2. 播放中追加第二首（追加前队列为空）→ actAdd 触发下一首预热
	e2 := EntryFromTrack(provider.Track{
		Ref:        "bili:BV1track2",
		Title:      "稻香",
		Artist:     "周杰伦",
		DurationMs: 223000,
	}, guest.ID)
	if err := r.AddFor(guest, e2); err != nil {
		t.Fatalf("AddFor e2: %v", err)
	}
	prewarmer.waitTrack(t, "bili:BV1track2")

	// 3. 追加第三首并切歌 → startPlayback 预热新的 queue[0]（第三首）
	e3 := EntryFromTrack(provider.Track{
		Ref:        "bili:BV1track3",
		Title:      "七里香",
		Artist:     "周杰伦",
		DurationMs: 299000,
	}, guest.ID)
	if err := r.AddFor(guest, e3); err != nil {
		t.Fatalf("AddFor e3: %v", err)
	}
	if err := r.Skip(); err != nil {
		t.Fatalf("Skip: %v", err)
	}
	prewarmer.waitTrack(t, "bili:BV1track3")
}

func TestRoomLyricsPrewarmNonBlocking(t *testing.T) {
	r, _ := newTestRoom(t, "")
	blocker := make(chan struct{})
	defer close(blocker)

	prewarmer := newFakeLyricsPrewarmer()
	prewarmer.blockCh = blocker
	r.SetLyricsPrewarmer(prewarmer)

	start := time.Now()
	if err := r.AddFor(guest, mkEntry("local:slow1", guest.ID)); err != nil {
		t.Fatalf("AddFor slow1: %v", err)
	}
	if _, err := r.Snapshot(guest); err != nil {
		t.Fatalf("Snapshot while prewarmer blocked: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("room actor blocked by prewarmer: took %v", elapsed)
	}
}

func TestManagerBroadcastLyricsChanged(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "mgr.db"), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := provider.NewRegistry()
	reg.Register(&playableTestProvider{})
	authm := auth.NewManager("pw", st)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	mgr := NewManager(ctx, st, authm, nil, reg, nil)
	prewarmer := newFakeLyricsPrewarmer()
	mgr.SetLyricsPrewarmer(prewarmer)

	roomA := mgr.Spawn(store.Room{ID: "roomA", Name: "Room A"})
	roomB := mgr.Spawn(store.Room{ID: "roomB", Name: "Room B"})

	cAPlay := newFakeClientConn("cA_play", InterestAll)
	cAQueue := newFakeClientConn("cA_queue", InterestQueue)
	cBPlay := newFakeClientConn("cB_play", InterestAll)

	roomA.Join(cAPlay)
	roomA.Join(cAQueue)
	roomB.Join(cBPlay)

	if err := roomA.AddFor(guest, mkEntry("bili:BV1match", guest.ID)); err != nil {
		t.Fatalf("roomA AddFor: %v", err)
	}
	if err := roomB.AddFor(guest, mkEntry("bili:BV1other", guest.ID)); err != nil {
		t.Fatalf("roomB AddFor: %v", err)
	}

	// 确认 Manager 注入的预热器已下发到 Spawn 的房间
	prewarmer.waitTrack(t, "bili:BV1match")
	prewarmer.waitTrack(t, "bili:BV1other")

	const updatedAt int64 = 1734350000000
	mgr.BroadcastLyricsChanged("bili:BV1match", updatedAt)

	msg := cAPlay.waitType(t, "lyrics.changed")
	data, ok := msg["data"].(map[string]any)
	if !ok {
		t.Fatalf("lyrics.changed data invalid: %#v", msg["data"])
	}
	if data["track_ref"] != "bili:BV1match" || data["updated_at"] != updatedAt {
		t.Fatalf("unexpected lyrics.changed payload: %+v", data)
	}

	// 仅订阅队列兴趣的连接与播放其他曲目的房间不得收到广播
	cAQueue.assertNoType(t, "lyrics.changed", 120*time.Millisecond)
	cBPlay.assertNoType(t, "lyrics.changed", 120*time.Millisecond)
}
