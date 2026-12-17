package lyrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

// fakeSourceProvider 模拟不实现 LyricsProvider 的来源（如 bili / local）。
type fakeSourceProvider struct {
	id     string
	mu     sync.RWMutex
	tracks map[provider.TrackRef]provider.Track
}

func newFakeSourceProvider(id string) *fakeSourceProvider {
	return &fakeSourceProvider{id: id, tracks: make(map[provider.TrackRef]provider.Track)}
}

func (f *fakeSourceProvider) ID() string { return f.id }

func (f *fakeSourceProvider) AddTrack(tr provider.Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tracks[tr.Ref] = tr
}

func (f *fakeSourceProvider) Search(_ context.Context, _ string, _, _ int) ([]provider.Track, error) {
	return nil, nil
}

func (f *fakeSourceProvider) GetTrack(_ context.Context, ref provider.TrackRef) (provider.Track, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	tr, ok := f.tracks[ref]
	if !ok {
		return provider.Track{}, fmt.Errorf("track not found: %s", ref)
	}
	return tr, nil
}

func (f *fakeSourceProvider) Resolve(_ context.Context, _ provider.TrackRef) (provider.StreamLocator, error) {
	return provider.StreamLocator{}, nil
}

// fakeLyricsProvider 模拟实现 provider.LyricsProvider 的来源（如 ncm / qq）。
type fakeLyricsProvider struct {
	id          string
	mu          sync.RWMutex
	tracks      map[provider.TrackRef]provider.Track
	lyrics      map[provider.TrackRef]provider.Lyrics
	searchFn    func(ctx context.Context, query string, limit int) ([]provider.Track, error)
	searchCalls atomic.Int32
	lyricsCalls atomic.Int32
}

func newFakeLyricsProvider(id string) *fakeLyricsProvider {
	return &fakeLyricsProvider{
		id:     id,
		tracks: make(map[provider.TrackRef]provider.Track),
		lyrics: make(map[provider.TrackRef]provider.Lyrics),
	}
}

func (f *fakeLyricsProvider) ID() string { return f.id }

func (f *fakeLyricsProvider) Add(tr provider.Track, lyr provider.Lyrics) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tracks[tr.Ref] = tr
	f.lyrics[tr.Ref] = lyr
}

func (f *fakeLyricsProvider) SetSearchFn(fn func(ctx context.Context, query string, limit int) ([]provider.Track, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchFn = fn
}

func (f *fakeLyricsProvider) Search(ctx context.Context, query string, limit, _ int) ([]provider.Track, error) {
	f.searchCalls.Add(1)
	f.mu.RLock()
	fn := f.searchFn
	var all []provider.Track
	if fn == nil {
		for _, tr := range f.tracks {
			all = append(all, tr)
		}
	}
	f.mu.RUnlock()
	if fn != nil {
		return fn(ctx, query, limit)
	}
	if len(all) > limit && limit > 0 {
		all = all[:limit]
	}
	return all, nil
}

func (f *fakeLyricsProvider) GetTrack(_ context.Context, ref provider.TrackRef) (provider.Track, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	tr, ok := f.tracks[ref]
	if !ok {
		return provider.Track{}, fmt.Errorf("track not found: %s", ref)
	}
	return tr, nil
}

func (f *fakeLyricsProvider) Resolve(_ context.Context, _ provider.TrackRef) (provider.StreamLocator, error) {
	return provider.StreamLocator{}, nil
}

func (f *fakeLyricsProvider) Lyrics(_ context.Context, ref provider.TrackRef) (provider.Lyrics, error) {
	f.lyricsCalls.Add(1)
	f.mu.RLock()
	defer f.mu.RUnlock()
	lyr, ok := f.lyrics[ref]
	if !ok {
		return provider.Lyrics{}, fmt.Errorf("no lyrics for %s", ref)
	}
	return lyr, nil
}

type testEnv struct {
	st   *store.Store
	reg  *provider.Registry
	bili *fakeSourceProvider
	loc  *fakeSourceProvider
	ncm  *fakeLyricsProvider
	qq   *fakeLyricsProvider
	now  time.Time
	mu   sync.Mutex
	svc  *Service
}

func newTestEnv(t *testing.T, opts ...Option) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "lyrics_test.db"), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := provider.NewRegistry()
	bili := newFakeSourceProvider("bili")
	loc := newFakeSourceProvider("local")
	ncm := newFakeLyricsProvider("ncm")
	qq := newFakeLyricsProvider("qq")
	reg.Register(bili)
	reg.Register(loc)
	reg.Register(ncm)
	reg.Register(qq)

	env := &testEnv{
		st:   st,
		reg:  reg,
		bili: bili,
		loc:  loc,
		ncm:  ncm,
		qq:   qq,
		now:  time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
	}
	allOpts := []Option{
		WithNow(func() time.Time {
			env.mu.Lock()
			defer env.mu.Unlock()
			return env.now
		}),
	}
	allOpts = append(allOpts, opts...)
	env.svc = NewService(st, reg, allOpts...)
	return env
}

func (e *testEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func TestLyricsProvidersOrder(t *testing.T) {
	env := newTestEnv(t)
	env.reg.Register(newFakeLyricsProvider("beta"))
	env.reg.Register(newFakeLyricsProvider("alpha"))

	got := env.svc.LyricsProviders()
	want := []string{"ncm", "qq", "alpha", "beta"}
	if !slices.Equal(got, want) {
		t.Fatalf("LyricsProviders() = %v, want %v", got, want)
	}
}

func TestGetNativeProviderPassthrough(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.ncm.Add(
		provider.Track{Ref: "ncm:186016", Title: "晴天", Artist: "周杰伦", DurationMs: 269000},
		provider.Lyrics{Type: "lrc", LRC: "[00:28.00]故事的小黄花", TLRC: "[00:28.00]Little yellow flower"},
	)

	res, err := env.svc.Get(ctx, "ncm:186016")
	if err != nil {
		t.Fatalf("Get native: %v", err)
	}
	if res.Meta.Source != "native" || res.Meta.Editable || res.Meta.OffsetMs != 0 {
		t.Fatalf("unexpected native meta: %+v", res.Meta)
	}
	if res.LRC != "[00:28.00]故事的小黄花" || res.TLRC != "[00:28.00]Little yellow flower" {
		t.Fatalf("unexpected native lyrics: %+v", res)
	}

	// 原生透传不得写入映射表
	if _, err := env.st.GetLyricsMapping(ctx, "ncm:186016"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("native provider should not write mapping, got err=%v", err)
	}

	// 原生无歌词返回 ErrNoLyricsAvailable
	if _, err := env.svc.Get(ctx, "ncm:missing"); !errors.Is(err, ErrNoLyricsAvailable) {
		t.Fatalf("expected ErrNoLyricsAvailable for missing native lyrics, got %v", err)
	}

	// 非法 ref 与未知 provider
	if _, err := env.svc.Get(ctx, "invalid-ref"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("expected ErrInvalidRef, got %v", err)
	}
	if _, err := env.svc.Get(ctx, "unknown:123"); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("expected ErrUnknownProvider, got %v", err)
	}
}

func TestAutoMatchPositiveAndCacheHit(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.bili.AddTrack(provider.Track{
		Ref:        "bili:BV1qingtian",
		Title:      "【4K60FPS】周杰伦 - 晴天 官方MV [Hi-Res无损音质]",
		Artist:     "搬运小能手",
		DurationMs: 269_000,
	})
	env.ncm.Add(
		provider.Track{Ref: "ncm:186016", Title: "晴天", Artist: "周杰伦", DurationMs: 269_400},
		provider.Lyrics{Type: "lrc", LRC: "[00:28.00]故事的小黄花"},
	)

	res, err := env.svc.Get(ctx, "bili:BV1qingtian")
	if err != nil {
		t.Fatalf("Get auto-match: %v", err)
	}
	if res.Type != "lrc" || res.Meta.Source != store.LyricsModeAuto || !res.Meta.Editable {
		t.Fatalf("unexpected auto-match result: %+v", res)
	}
	if res.Meta.MatchedTrackRef != "ncm:186016" || res.Meta.MatchedProvider != "ncm" {
		t.Fatalf("unexpected matched ref/provider: %+v", res.Meta)
	}
	if res.LRC != "[00:28.00]故事的小黄花" {
		t.Fatalf("unexpected LRC: %q", res.LRC)
	}

	callsAfterFirst := env.ncm.searchCalls.Load()
	if callsAfterFirst == 0 {
		t.Fatalf("expected at least 1 search call on cache miss")
	}

	// 二次 Get 应直接命中 DB 缓存，不再触发任何 Search
	res2, err := env.svc.Get(ctx, "bili:BV1qingtian")
	if err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if res2.LRC != res.LRC || res2.Meta.MatchedTrackRef != "ncm:186016" {
		t.Fatalf("second Get mismatch: %+v", res2)
	}
	if env.ncm.searchCalls.Load() != callsAfterFirst {
		t.Fatalf("expected DB cache hit without extra Search calls, got %d -> %d",
			callsAfterFirst, env.ncm.searchCalls.Load())
	}
}

func TestAutoMatchDurationReject(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.bili.AddTrack(provider.Track{
		Ref:        "bili:BV1long",
		Title:      "周杰伦 - 晴天",
		Artist:     "UP",
		DurationMs: 269_000,
	})
	env.ncm.Add(
		provider.Track{Ref: "ncm:wrongdur", Title: "晴天", Artist: "周杰伦", DurationMs: 320_000}, // +51s
		provider.Lyrics{Type: "lrc", LRC: "[00:10.00]歌词"},
	)

	res, err := env.svc.Get(ctx, "bili:BV1long")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if res.Type != "none" || res.Meta.Source != "unmatched" || res.LRC != "" {
		t.Fatalf("expected type=none source=unmatched due to >30s duration diff, got %+v", res)
	}
}

func TestAutoMatchSkipsInstrumental(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.bili.AddTrack(provider.Track{
		Ref:        "bili:BV1inst",
		Title:      "米津玄師 - Lemon",
		Artist:     "字幕组",
		DurationMs: 255_000,
	})
	// ncm 候选分数更高但歌词为“纯音乐，请欣赏”
	env.ncm.Add(
		provider.Track{Ref: "ncm:inst1", Title: "Lemon", Artist: "米津玄師", DurationMs: 255_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:00.00]纯音乐，请欣赏"},
	)
	// qq 候选有真实歌词
	env.qq.Add(
		provider.Track{Ref: "qq:real1", Title: "Lemon", Artist: "米津玄師", DurationMs: 256_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:01.50]夢ならばどれほどよかったでしょう", TLRC: "[00:01.50]如果这是一场梦该有多好"},
	)

	res, err := env.svc.Get(ctx, "bili:BV1inst")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if res.Meta.Source != store.LyricsModeAuto || res.Meta.MatchedTrackRef != "qq:real1" {
		t.Fatalf("expected instrumental ncm candidate to be skipped in favor of qq:real1, got %+v", res)
	}
	if res.TLRC == "" {
		t.Fatalf("expected TLRC to be preserved")
	}
}

func TestAutoMatchTieBreakTLRCAndProviderPriority(t *testing.T) {
	t.Run("tlrc_wins_within_score_band", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()

		env.bili.AddTrack(provider.Track{
			Ref:        "bili:BV1tlrc",
			Title:      "YOASOBI「アイドル」",
			DurationMs: 213_000,
		})
		// ncm 分数略高（时长差 0ms），无翻译
		env.ncm.Add(
			provider.Track{Ref: "ncm:idol", Title: "アイドル", Artist: "YOASOBI", DurationMs: 213_000},
			provider.Lyrics{Type: "lrc", LRC: "[00:05.00]無敵の笑顔で荒らすメディア"},
		)
		// qq 时长差 4s（分数低 ~0.024，仍在 0.03 带宽内），有翻译
		env.qq.Add(
			provider.Track{Ref: "qq:idol", Title: "アイドル", Artist: "YOASOBI", DurationMs: 217_000},
			provider.Lyrics{Type: "lrc", LRC: "[00:05.00]無敵の笑顔で荒らすメディア", TLRC: "[00:05.00]用无敌的笑容席卷媒体"},
		)

		res, err := env.svc.Get(ctx, "bili:BV1tlrc")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if res.Meta.MatchedTrackRef != "qq:idol" {
			t.Fatalf("expected qq:idol (with TLRC) to win tie-break, got %+v", res.Meta)
		}
	})

	t.Run("ncm_wins_over_qq_on_equal_tlrc", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()

		env.bili.AddTrack(provider.Track{
			Ref:        "bili:BV1prio",
			Title:      "YOASOBI「アイドル」",
			DurationMs: 213_000,
		})
		env.ncm.Add(
			provider.Track{Ref: "ncm:idol", Title: "アイドル", Artist: "YOASOBI", DurationMs: 213_000},
			provider.Lyrics{Type: "lrc", LRC: "[00:05.00]無敵の笑顔", TLRC: "[00:05.00]无敌的笑容"},
		)
		env.qq.Add(
			provider.Track{Ref: "qq:idol", Title: "アイドル", Artist: "YOASOBI", DurationMs: 213_000},
			provider.Lyrics{Type: "lrc", LRC: "[00:05.00]無敵の笑顔", TLRC: "[00:05.00]无敌的笑容"},
		)

		res, err := env.svc.Get(ctx, "bili:BV1prio")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if res.Meta.MatchedTrackRef != "ncm:idol" {
			t.Fatalf("expected ncm:idol to win over qq:idol on equal TLRC, got %+v", res.Meta)
		}
	})
}

func TestAutoMatchMissNegativeCacheAndTTLExpiry(t *testing.T) {
	env := newTestEnv(t, WithMissTTL(2*time.Hour))
	ctx := context.Background()

	env.bili.AddTrack(provider.Track{
		Ref:        "bili:BV1miss",
		Title:      "陈奕迅 - 富士山下",
		DurationMs: 259_000,
	})

	// 1. 首次搜索无候选 → 落库 mode=miss + expires_at，对外返回 type=none / source=unmatched
	res1, err := env.svc.Get(ctx, "bili:BV1miss")
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	if res1.Type != "none" || res1.Meta.Source != "unmatched" || res1.LRC != "" {
		t.Fatalf("expected type=none source=unmatched, got %+v", res1)
	}
	m, err := env.st.GetLyricsMapping(ctx, "bili:BV1miss")
	if err != nil {
		t.Fatalf("GetLyricsMapping: %v", err)
	}
	if m.Mode != store.LyricsModeMiss || m.ExpiresAt <= m.UpdatedAt {
		t.Fatalf("unexpected miss row: %+v", m)
	}

	// 2. TTL 内（前进 1 小时）即使曲库上架了歌词，也不触发新搜索
	env.ncm.Add(
		provider.Track{Ref: "ncm:fuji", Title: "富士山下", Artist: "陈奕迅", DurationMs: 259_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:15.00]拦路雨偏似雪花"},
	)
	callsBefore := env.ncm.searchCalls.Load()
	env.advance(1 * time.Hour)

	res2, err := env.svc.Get(ctx, "bili:BV1miss")
	if err != nil {
		t.Fatalf("second Get within TTL: %v", err)
	}
	if res2.Type != "none" || res2.Meta.Source != "unmatched" {
		t.Fatalf("expected negative cache hit (type=none, source=unmatched) within TTL, got %+v", res2)
	}
	if env.ncm.searchCalls.Load() != callsBefore {
		t.Fatalf("expected 0 extra Search calls within miss TTL, got %d -> %d",
			callsBefore, env.ncm.searchCalls.Load())
	}

	// 3. 超过 TTL（再前进 2 小时）→ 重新匹配成功并更新为 mode=auto
	env.advance(2 * time.Hour)
	res3, err := env.svc.Get(ctx, "bili:BV1miss")
	if err != nil {
		t.Fatalf("third Get after TTL: %v", err)
	}
	if res3.Type != "lrc" || res3.Meta.Source != store.LyricsModeAuto || res3.Meta.MatchedTrackRef != "ncm:fuji" {
		t.Fatalf("expected rematch after TTL expiry to succeed, got %+v", res3)
	}
}

func TestGetSingleflightConcurrencyDedup(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.bili.AddTrack(provider.Track{
		Ref:        "bili:BV1sf",
		Title:      "周杰伦 - 稻香",
		DurationMs: 223_000,
	})

	searchStarted := make(chan struct{})
	releaseSearch := make(chan struct{})
	var once sync.Once

	env.ncm.Add(
		provider.Track{Ref: "ncm:daoxiang", Title: "稻香", Artist: "周杰伦", DurationMs: 223_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:30.00]对这个世界如果你有太多的抱怨"},
	)
	env.ncm.SetSearchFn(func(ctx context.Context, query string, limit int) ([]provider.Track, error) {
		once.Do(func() { close(searchStarted) })
		<-releaseSearch
		return []provider.Track{
			{Ref: "ncm:daoxiang", Title: "稻香", Artist: "周杰伦", DurationMs: 223_000},
		}, nil
	})

	const workers = 10
	results := make([]Result, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = env.svc.Get(ctx, "bili:BV1sf")
		}(i)
	}

	// 等第一个并发请求真正进入 Search，并给其余 goroutine 一小段时间全部汇入 singleflight
	<-searchStarted
	time.Sleep(30 * time.Millisecond)
	close(releaseSearch)
	wg.Wait()

	if got := env.ncm.searchCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream Search call under %d concurrent Get calls, got %d", workers, got)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d error: %v", i, errs[i])
		}
		if results[i].Meta.MatchedTrackRef != "ncm:daoxiang" || results[i].LRC == "" {
			t.Fatalf("worker %d unexpected result: %+v", i, results[i])
		}
	}
}

func TestPrewarm(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// 原生 provider 调用 Prewarm 不触发 Search
	env.svc.Prewarm(ctx, provider.Track{Ref: "ncm:999", Title: "Native"})
	time.Sleep(15 * time.Millisecond)
	if env.ncm.searchCalls.Load() != 0 {
		t.Fatalf("Prewarm should ignore native provider")
	}

	// 非原生来源预热应异步完成并写入 DB
	tr := provider.Track{
		Ref:        "bili:BV1warm",
		Title:      "林俊杰《江南》",
		DurationMs: 267_000,
	}
	env.bili.AddTrack(tr)
	env.ncm.Add(
		provider.Track{Ref: "ncm:jiangnan", Title: "江南", Artist: "林俊杰", DurationMs: 267_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:18.00]风到这里就是粘"},
	)

	env.svc.Prewarm(ctx, tr)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m, err := env.st.GetLyricsMapping(ctx, "bili:BV1warm"); err == nil && m.Mode == store.LyricsModeAuto {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected Prewarm to populate auto mapping in DB")
}

func TestSearchCandidates(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.ncm.SetSearchFn(func(ctx context.Context, query string, limit int) ([]provider.Track, error) {
		return []provider.Track{
			{Ref: "ncm:1", Title: "晴天", Artist: "周杰伦", DurationMs: 269000, CoverURL: "https://ncm.example/1.jpg"},
			{Ref: "ncm:2", Title: "晴天 (Live)", Artist: "周杰伦", DurationMs: 270000},
		}, nil
	})
	env.qq.SetSearchFn(func(ctx context.Context, query string, limit int) ([]provider.Track, error) {
		return []provider.Track{
			{Ref: "qq:1", Title: "晴天", Artist: "周杰伦", DurationMs: 269000, CoverURL: "https://qq.example/1.jpg"},
			{Ref: "qq:2", Title: "晴天 (伴奏)", Artist: "周杰伦", DurationMs: 269000},
		}, nil
	})

	// 1. 聚合检索并限制 limit=3（按优先级交错合并：ncm:1, qq:1, ncm:2）；"" 与 "all"/" ALL " 等价
	for _, pid := range []string{"", "all", " ALL "} {
		cands, err := env.svc.SearchCandidates(ctx, "晴天", pid, 3)
		if err != nil {
			t.Fatalf("SearchCandidates(%q): %v", pid, err)
		}
		if len(cands) != 3 || cands[0].TrackRef != "ncm:1" || cands[1].TrackRef != "qq:1" || cands[2].TrackRef != "ncm:2" {
			t.Fatalf("SearchCandidates(%q) unexpected aggregate candidates: %+v", pid, cands)
		}
		if cands[0].CoverURL != "https://ncm.example/1.jpg" {
			t.Fatalf("CoverURL should remain raw for httpapi layer, got %q", cands[0].CoverURL)
		}
	}

	// 2. 指定单一 provider
	qqOnly, err := env.svc.SearchCandidates(ctx, "晴天", "qq", 10)
	if err != nil {
		t.Fatalf("SearchCandidates qq: %v", err)
	}
	if len(qqOnly) != 2 || qqOnly[0].Provider != "qq" {
		t.Fatalf("unexpected qq-only candidates: %+v", qqOnly)
	}

	// 3. 异常 provider 校验
	if _, err := env.svc.SearchCandidates(ctx, "晴天", "nope", 10); !errors.Is(err, ErrUnknownProvider) {
		t.Fatalf("expected ErrUnknownProvider, got %v", err)
	}
	if _, err := env.svc.SearchCandidates(ctx, "晴天", "bili", 10); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("expected ErrUnsupportedProvider for bili, got %v", err)
	}
}

func TestManualBindCustomNoneOffsetResetAndList(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	env.bili.AddTrack(provider.Track{
		Ref:        "bili:BV1edit",
		Title:      "【4K】陈奕迅 - 十年",
		Artist:     "音乐号",
		DurationMs: 205_000,
	})
	env.loc.AddTrack(provider.Track{
		Ref:        "local:song1",
		Title:      "夜曲",
		Artist:     "周杰伦",
		DurationMs: 226_000,
	})
	env.qq.Add(
		provider.Track{Ref: "qq:shinian", Title: "十年", Artist: "陈奕迅", DurationMs: 205_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:10.00]如果那两个字没有颤抖", TLRC: "[00:10.00]If those two words didn't tremble"},
	)
	env.ncm.Add(
		provider.Track{Ref: "ncm:shinian", Title: "十年", Artist: "陈奕迅", DurationMs: 205_000},
		provider.Lyrics{Type: "lrc", LRC: "[00:12.00]如果那两个字没有颤抖"},
	)

	// 1. 原生来源禁止人工编辑，非法参数与越界偏移被拒绝
	if _, err := env.svc.BindManual(ctx, "ncm:shinian", "qq:shinian", 0, "admin"); !errors.Is(err, ErrNativeProvider) {
		t.Fatalf("expected ErrNativeProvider on BindManual native source, got %v", err)
	}
	if _, err := env.svc.BindManual(ctx, "bili:BV1edit", "bili:BV1edit", 0, "admin"); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("expected ErrUnsupportedProvider on BindManual non-lyrics target, got %v", err)
	}
	if _, err := env.svc.BindManual(ctx, "bili:BV1edit", "qq:missing", 0, "admin"); !errors.Is(err, ErrNoLyricsAvailable) {
		t.Fatalf("expected ErrNoLyricsAvailable on BindManual target without lyrics, got %v", err)
	}
	if _, err := env.svc.BindManual(ctx, "bili:BV1edit", "qq:shinian", MaxOffsetMs+1, "admin"); !errors.Is(err, ErrInvalidOffset) {
		t.Fatalf("expected ErrInvalidOffset on BindManual out-of-range offset, got %v", err)
	}

	// 2. BindManual 成功（带初始偏移 -500ms：返回实时平移，DB 保留未偏移快照）
	manualRes, err := env.svc.BindManual(ctx, "bili:BV1edit", "qq:shinian", -500, "user-1")
	if err != nil {
		t.Fatalf("BindManual: %v", err)
	}
	if manualRes.Type != "lrc" || manualRes.Meta.Source != store.LyricsModeManual || manualRes.Meta.MatchedTrackRef != "qq:shinian" || manualRes.Meta.UpdatedBy != "user-1" || manualRes.Meta.OffsetMs != -500 {
		t.Fatalf("unexpected manual bind result: %+v", manualRes)
	}
	if !strings.Contains(manualRes.LRC, "[00:09.50]") || !strings.Contains(manualRes.TLRC, "[00:09.50]") {
		t.Fatalf("expected BindManual to shift LRC & TLRC by initial offset -500ms, got %+v", manualRes)
	}
	initialRow, err := env.st.GetLyricsMapping(ctx, "bili:BV1edit")
	if err != nil {
		t.Fatalf("GetLyricsMapping after BindManual: %v", err)
	}
	if !strings.Contains(initialRow.LRC, "[00:10.00]") || initialRow.OffsetMs != -500 {
		t.Fatalf("DB should preserve unshifted raw LRC + initial offset_ms, got %+v", initialRow)
	}

	// 3. SetOffset 实时平移返回结果，且数据库保留原始未偏移快照
	shiftedRes, err := env.svc.SetOffset(ctx, "bili:BV1edit", 1500, "user-2")
	if err != nil {
		t.Fatalf("SetOffset: %v", err)
	}
	if shiftedRes.Type != "lrc" || shiftedRes.Meta.OffsetMs != 1500 || !strings.Contains(shiftedRes.LRC, "[00:11.50]") || !strings.Contains(shiftedRes.TLRC, "[00:11.50]") {
		t.Fatalf("expected shifted LRC & TLRC by +1500ms, got %+v", shiftedRes)
	}
	storedRow, err := env.st.GetLyricsMapping(ctx, "bili:BV1edit")
	if err != nil {
		t.Fatalf("GetLyricsMapping: %v", err)
	}
	if !strings.Contains(storedRow.LRC, "[00:10.00]") || storedRow.OffsetMs != 1500 {
		t.Fatalf("DB should preserve unshifted raw LRC + offset_ms, got %+v", storedRow)
	}

	// 4. SetCustom（含初始偏移）与非法输入校验
	if _, err := env.svc.SetCustom(ctx, "local:song1", "not an lrc", "", 0, "user-1"); !errors.Is(err, ErrInvalidLyrics) {
		t.Fatalf("expected ErrInvalidLyrics for non-LRC custom text, got %v", err)
	}
	if _, err := env.svc.SetCustom(ctx, "local:song1", "[00:01.00]ok", "", MaxOffsetMs+1, "user-1"); !errors.Is(err, ErrInvalidOffset) {
		t.Fatalf("expected ErrInvalidOffset, got %v", err)
	}
	customRes, err := env.svc.SetCustom(ctx, "local:song1", "[00:05.00]一群嗜血的蚂蚁", "[00:05.00]A swarm of ants", -500, "user-1")
	if err != nil {
		t.Fatalf("SetCustom: %v", err)
	}
	if customRes.Type != "lrc" || customRes.Meta.Source != store.LyricsModeCustom || !strings.Contains(customRes.LRC, "[00:04.50]") || customRes.Meta.OffsetMs != -500 {
		t.Fatalf("unexpected custom result: %+v", customRes)
	}

	// 5. ListMappings 校验分页、筛选与 HasTLRC
	items, total, err := env.svc.ListMappings(ctx, store.LyricsMappingFilter{})
	if err != nil {
		t.Fatalf("ListMappings: %v", err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("expected 2 mappings, got total=%d len=%d", total, len(items))
	}
	for _, it := range items {
		if !it.HasTLRC {
			t.Errorf("expected HasTLRC=true for %s", it.SourceTrackRef)
		}
	}

	// 6. MarkNone 永久阻止自动匹配（返回 type=none / source=none），且禁止 SetOffset
	noneRes, err := env.svc.MarkNone(ctx, "bili:BV1edit", "admin")
	if err != nil {
		t.Fatalf("MarkNone: %v", err)
	}
	if noneRes.Type != "none" || noneRes.Meta.Source != "none" || noneRes.LRC != "" {
		t.Fatalf("unexpected MarkNone result: %+v", noneRes)
	}
	callsBefore := env.ncm.searchCalls.Load()
	gotNone, err := env.svc.Get(ctx, "bili:BV1edit")
	if err != nil || gotNone.Type != "none" || gotNone.Meta.Source != "none" || gotNone.LRC != "" {
		t.Fatalf("expected Get to respect mode=none (type=none, source=none), got res=%+v err=%v", gotNone, err)
	}
	if env.ncm.searchCalls.Load() != callsBefore {
		t.Fatalf("mode=none must never trigger Search")
	}
	if _, err := env.svc.SetOffset(ctx, "bili:BV1edit", 100, "admin"); !errors.Is(err, ErrMappingNotFound) {
		t.Fatalf("expected ErrMappingNotFound when setting offset on mode=none, got %v", err)
	}

	// 7. Reset(rematch=false) 删除映射并返回 type=none / source=unmatched，Reset(rematch=true) 立即重新自动匹配
	resetRes, err := env.svc.Reset(ctx, "bili:BV1edit", false)
	if err != nil {
		t.Fatalf("Reset(false): %v", err)
	}
	if resetRes.Type != "none" || resetRes.Meta.Source != "unmatched" || !resetRes.Meta.Editable {
		t.Fatalf("expected type=none source=unmatched after Reset(false), got %+v", resetRes)
	}
	if _, err := env.st.GetLyricsMapping(ctx, "bili:BV1edit"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected mapping deleted after Reset(false), got err=%v", err)
	}

	rematchRes, err := env.svc.Reset(ctx, "bili:BV1edit", true)
	if err != nil {
		t.Fatalf("Reset(true): %v", err)
	}
	if rematchRes.Type != "lrc" || rematchRes.Meta.Source != store.LyricsModeAuto || rematchRes.LRC == "" {
		t.Fatalf("expected auto rematch after Reset(true), got %+v", rematchRes)
	}
}
