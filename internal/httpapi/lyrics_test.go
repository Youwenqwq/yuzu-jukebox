package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/youwenqwq/yuzu-jukebox/internal/auth"
	"github.com/youwenqwq/yuzu-jukebox/internal/control"
	"github.com/youwenqwq/yuzu-jukebox/internal/lyrics"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/room"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
	"github.com/youwenqwq/yuzu-jukebox/internal/wsapi"
)

type fakeLyricsSourceProvider struct {
	id     string
	mu     sync.RWMutex
	tracks map[provider.TrackRef]provider.Track
	err    error
}

func newFakeLyricsSourceProvider(id string) *fakeLyricsSourceProvider {
	return &fakeLyricsSourceProvider{id: id, tracks: map[provider.TrackRef]provider.Track{}}
}

func (f *fakeLyricsSourceProvider) ID() string { return f.id }

func (f *fakeLyricsSourceProvider) AddTrack(tr provider.Track) {
	f.mu.Lock()
	f.tracks[tr.Ref] = tr
	f.mu.Unlock()
}

func (f *fakeLyricsSourceProvider) Search(context.Context, string, int, int) ([]provider.Track, error) {
	return nil, nil
}

func (f *fakeLyricsSourceProvider) GetTrack(_ context.Context, ref provider.TrackRef) (provider.Track, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.err != nil {
		return provider.Track{}, f.err
	}
	tr, ok := f.tracks[ref]
	if !ok {
		return provider.Track{}, fmt.Errorf("not found: %s", ref)
	}
	return tr, nil
}

func (f *fakeLyricsSourceProvider) Resolve(context.Context, provider.TrackRef) (provider.StreamLocator, error) {
	return provider.StreamLocator{}, nil
}

type fakeNativeLyricsProvider struct {
	id        string
	mu        sync.RWMutex
	tracks    map[provider.TrackRef]provider.Track
	lyrics    map[provider.TrackRef]provider.Lyrics
	searchSeq []provider.Track
	searchErr error
	lyricsErr error
}

func newFakeNativeLyricsProvider(id string) *fakeNativeLyricsProvider {
	return &fakeNativeLyricsProvider{
		id:     id,
		tracks: map[provider.TrackRef]provider.Track{},
		lyrics: map[provider.TrackRef]provider.Lyrics{},
	}
}

func (f *fakeNativeLyricsProvider) ID() string { return f.id }

func (f *fakeNativeLyricsProvider) Add(tr provider.Track, lyr provider.Lyrics) {
	f.mu.Lock()
	f.tracks[tr.Ref] = tr
	f.lyrics[tr.Ref] = lyr
	f.searchSeq = append(f.searchSeq, tr)
	f.mu.Unlock()
}

func (f *fakeNativeLyricsProvider) Search(_ context.Context, query string, limit, _ int) ([]provider.Track, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	var matched []provider.Track
	q := strings.ToLower(strings.TrimSpace(query))
	for _, tr := range f.searchSeq {
		if q == "" || strings.Contains(strings.ToLower(tr.Title+" "+tr.Artist), q) || strings.Contains(q, strings.ToLower(tr.Title)) {
			matched = append(matched, tr)
		}
	}
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, nil
}

func (f *fakeNativeLyricsProvider) GetTrack(_ context.Context, ref provider.TrackRef) (provider.Track, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	tr, ok := f.tracks[ref]
	if !ok {
		return provider.Track{}, fmt.Errorf("not found: %s", ref)
	}
	return tr, nil
}

func (f *fakeNativeLyricsProvider) Resolve(context.Context, provider.TrackRef) (provider.StreamLocator, error) {
	return provider.StreamLocator{}, nil
}

func (f *fakeNativeLyricsProvider) Lyrics(_ context.Context, ref provider.TrackRef) (provider.Lyrics, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.lyricsErr != nil {
		return provider.Lyrics{}, f.lyricsErr
	}
	lyr, ok := f.lyrics[ref]
	if !ok {
		return provider.Lyrics{}, fmt.Errorf("upstream no lyrics for %s", ref)
	}
	return lyr, nil
}

type lyricsTestFixture struct {
	t         *testing.T
	st        *store.Store
	authm     *auth.Manager
	rooms     *room.Manager
	bili      *fakeLyricsSourceProvider
	loc       *fakeLyricsSourceProvider
	ncm       *fakeNativeLyricsProvider
	qq        *fakeNativeLyricsProvider
	svc       *lyrics.Service
	handler   http.Handler
	listener  string
	requester string
	admin     string
}

func newLyricsTestFixture(t *testing.T) *lyricsTestFixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "lyrics_http.db"), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := provider.NewRegistry()
	bili := newFakeLyricsSourceProvider("bili")
	loc := newFakeLyricsSourceProvider("local")
	ncm := newFakeNativeLyricsProvider("ncm")
	qq := newFakeNativeLyricsProvider("qq")
	reg.Register(bili)
	reg.Register(loc)
	reg.Register(ncm)
	reg.Register(qq)

	authm := auth.NewManager("admin-pw", st)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	svc := lyrics.NewService(st, reg)
	rooms := room.NewManager(ctx, st, authm, nil, reg, nil)
	rooms.SetLyricsPrewarmer(svc)
	controls := control.NewService(rooms, reg, control.NewAuthorizer(st))
	ws := wsapi.NewServer(authm, nil, controls, st)

	srv := NewServer(st, authm, nil, nil, rooms, reg, nil, nil, controls, ws, nil, nil, false, 1<<20)
	srv.SetLyricsService(svc)

	listenerTok := authm.IssueSession(auth.Identity{
		ID: "u_listener", Name: "Listener", Kind: "guest", Roles: []string{auth.RoleListener},
	})
	requesterTok := authm.IssueSession(auth.Identity{
		ID: "u_requester", Name: "Requester", Kind: "guest", Roles: []string{auth.RoleListener, auth.RoleRequester},
	})
	adminTok := authm.IssueSession(auth.Identity{
		ID: "u_admin", Name: "Admin", Kind: "password", Roles: []string{auth.RoleListener, auth.RoleRequester, auth.RoleMediaAdmin, auth.RoleRoomAdmin},
	})

	return &lyricsTestFixture{
		t:         t,
		st:        st,
		authm:     authm,
		rooms:     rooms,
		bili:      bili,
		loc:       loc,
		ncm:       ncm,
		qq:        qq,
		svc:       svc,
		handler:   srv.Handler(),
		listener:  listenerTok,
		requester: requesterTok,
		admin:     adminTok,
	}
}

func (f *lyricsTestFixture) do(method, path, token string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var rbody *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("marshal body: %v", err)
		}
		rbody = bytes.NewReader(b)
	} else {
		rbody = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rbody)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func TestLyricsAuthAndRoles(t *testing.T) {
	f := newLyricsTestFixture(t)
	f.ncm.Add(
		provider.Track{Ref: "ncm:186016", Title: "晴天", Artist: "周杰伦", DurationMs: 269000, CoverURL: "https://p1.music.126.net/a.jpg"},
		provider.Lyrics{Type: "lrc", LRC: "[00:28.00]故事的小黄花"},
	)

	// 未登录 → 全部 401
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/lyrics?track_ref=ncm:186016", nil},
		{http.MethodGet, "/api/v1/lyrics/search?q=晴天", nil},
		{http.MethodPut, "/api/v1/lyrics", map[string]any{"track_ref": "bili:BV1a", "mode": "none"}},
		{http.MethodDelete, "/api/v1/lyrics?track_ref=bili:BV1a", nil},
		{http.MethodGet, "/api/v1/lyrics/mappings", nil},
	} {
		rec := f.do(tc.method, tc.path, "", tc.body)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("unauth %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// 仅 listener：GET /api/v1/lyrics 允许，其余 4 个端点返回 403
	if rec := f.do(http.MethodGet, "/api/v1/lyrics?track_ref=ncm:186016", f.listener, nil); rec.Code != http.StatusOK {
		t.Fatalf("listener GET /api/v1/lyrics = %d, want 200", rec.Code)
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/lyrics/search?q=晴天", nil},
		{http.MethodPut, "/api/v1/lyrics", map[string]any{"track_ref": "bili:BV1a", "mode": "none"}},
		{http.MethodDelete, "/api/v1/lyrics?track_ref=bili:BV1a", nil},
		{http.MethodGet, "/api/v1/lyrics/mappings", nil},
	} {
		rec := f.do(tc.method, tc.path, f.listener, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("listener %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// requester：允许 search / PUT / DELETE，禁止 mappings (403)
	if rec := f.do(http.MethodGet, "/api/v1/lyrics/search?q=晴天", f.requester, nil); rec.Code != http.StatusOK {
		t.Fatalf("requester search = %d, want 200", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/v1/lyrics/mappings", f.requester, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("requester mappings = %d, want 403", rec.Code)
	}

	// media_admin：允许 mappings
	if rec := f.do(http.MethodGet, "/api/v1/lyrics/mappings", f.admin, nil); rec.Code != http.StatusOK {
		t.Fatalf("admin mappings = %d, want 200", rec.Code)
	}
}

func TestGetLyricsEndpoints(t *testing.T) {
	f := newLyricsTestFixture(t)
	f.ncm.Add(
		provider.Track{Ref: "ncm:186016", Title: "晴天", Artist: "周杰伦", DurationMs: 269000},
		provider.Lyrics{Type: "lrc", LRC: "[00:28.00]故事的小黄花", TLRC: "[00:28.00]Little yellow flower"},
	)
	f.bili.AddTrack(provider.Track{
		Ref: "bili:BV1qingtian", Title: "【4K】周杰伦 - 晴天 官方MV", Artist: "搬运君", DurationMs: 269200,
	})
	f.bili.AddTrack(provider.Track{
		Ref: "bili:BV1nomatch", Title: "完全找不到的独立实验音轨", Artist: "未知作者", DurationMs: 180000,
	})

	// 参数校验
	for _, q := range []string{"", "?track_ref=invalid", "?track_ref=unknown:123"} {
		rec := f.do(http.MethodGet, "/api/v1/lyrics"+q, f.listener, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET /api/v1/lyrics%s = %d, want 400", q, rec.Code)
		}
	}

	// 原生透传
	rec := f.do(http.MethodGet, "/api/v1/lyrics?track_ref=ncm:186016", f.listener, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("native GET = %d: %s", rec.Code, rec.Body.String())
	}
	var nativeRes lyrics.Result
	if err := json.NewDecoder(rec.Body).Decode(&nativeRes); err != nil {
		t.Fatalf("decode native: %v", err)
	}
	if nativeRes.Meta.Source != "native" || nativeRes.Meta.Editable || nativeRes.LRC == "" || nativeRes.TLRC == "" {
		t.Fatalf("unexpected native result: %+v", nativeRes)
	}

	// 原生上游报错 → 502 provider_error
	rec = f.do(http.MethodGet, "/api/v1/lyrics?track_ref=ncm:doesnotexist", f.listener, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("native upstream err = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}

	// 非原生自动匹配命中
	rec = f.do(http.MethodGet, "/api/v1/lyrics?track_ref=bili:BV1qingtian", f.listener, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("bili auto-match = %d: %s", rec.Code, rec.Body.String())
	}
	var autoRes lyrics.Result
	if err := json.NewDecoder(rec.Body).Decode(&autoRes); err != nil {
		t.Fatalf("decode auto: %v", err)
	}
	if autoRes.Meta.Source != store.LyricsModeAuto || !autoRes.Meta.Editable || autoRes.Meta.MatchedTrackRef != "ncm:186016" {
		t.Fatalf("unexpected auto result: %+v", autoRes)
	}

	// 非原生未命中 → 200 OK + source=unmatched + suggested_query
	rec = f.do(http.MethodGet, "/api/v1/lyrics?track_ref=bili:BV1nomatch", f.listener, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("bili miss = %d: %s", rec.Code, rec.Body.String())
	}
	var missRes lyrics.Result
	if err := json.NewDecoder(rec.Body).Decode(&missRes); err != nil {
		t.Fatalf("decode miss: %v", err)
	}
	if missRes.Meta.Source != "unmatched" || !missRes.Meta.Editable || missRes.LRC != "" || missRes.Meta.SuggestedQuery == "" {
		t.Fatalf("unexpected miss result: %+v", missRes)
	}
}

func TestSearchLyricsCoverProxyAndSuggestedQuery(t *testing.T) {
	f := newLyricsTestFixture(t)
	f.ncm.Add(
		provider.Track{
			Ref: "ncm:186016", Title: "晴天", Artist: "周杰伦", Album: "叶惠美", DurationMs: 269000,
			CoverURL: "https://p1.music.126.net/raw-cover.jpg",
		},
		provider.Lyrics{Type: "lrc", LRC: "[00:28.00]故事的小黄花"},
	)
	f.qq.Add(
		provider.Track{
			Ref: "qq:0039MnYb0qxYhV", Title: "晴天", Artist: "周杰伦", Album: "叶惠美", DurationMs: 269000,
			CoverURL: "https://y.qq.com/music/photo_new/raw.jpg",
		},
		provider.Lyrics{Type: "lrc", LRC: "[00:28.00]故事的小黄花"},
	)
	f.bili.AddTrack(provider.Track{
		Ref: "bili:BV1qingtian", Title: "【Hi-Res】周杰伦 - 晴天 官方MV", Artist: "搬运君", DurationMs: 269000,
	})

	// 校验非法参数
	for _, qs := range []string{
		"",
		"?q=晴天&provider=unknown",
		"?q=晴天&provider=bili",
		"?q=晴天&limit=0",
		"?q=晴天&limit=abc",
	} {
		rec := f.do(http.MethodGet, "/api/v1/lyrics/search"+qs, f.requester, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET /api/v1/lyrics/search%s = %d, want 400", qs, rec.Code)
		}
	}

	// 聚合搜索 + 封面代理改写不变量
	rec := f.do(http.MethodGet, "/api/v1/lyrics/search?q="+url.QueryEscape("晴天"), f.requester, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("aggregate search = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Query      string             `json:"query"`
		Providers  []string           `json:"providers"`
		Candidates []lyrics.Candidate `json:"candidates"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if out.Query != "晴天" {
		t.Fatalf("query = %q, want 晴天", out.Query)
	}
	if !slices.Equal(out.Providers, []string{"ncm", "qq"}) {
		t.Fatalf("providers = %v, want [ncm qq]", out.Providers)
	}
	if len(out.Candidates) != 2 {
		t.Fatalf("candidates len = %d, want 2: %+v", len(out.Candidates), out.Candidates)
	}
	for _, c := range out.Candidates {
		wantCover := "/api/v1/cover/" + url.PathEscape(c.TrackRef)
		if c.CoverURL != wantCover {
			t.Fatalf("cover proxy invariant violated for %s: got %q, want %q", c.TrackRef, c.CoverURL, wantCover)
		}
	}

	// q 为空但传 track_ref → 自动清洗出建议关键词并检索
	rec = f.do(http.MethodGet, "/api/v1/lyrics/search?track_ref="+url.QueryEscape("bili:BV1qingtian")+"&provider=ncm", f.requester, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("suggested query search = %d: %s", rec.Code, rec.Body.String())
	}
	out.Candidates = nil
	out.Providers = nil
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode suggested search: %v", err)
	}
	if out.Query == "" || !slices.Equal(out.Providers, []string{"ncm"}) || len(out.Candidates) != 1 {
		t.Fatalf("unexpected suggested search result: %+v", out)
	}

	// 单源指定且上游报错 → 502；聚合搜索单源报错容错 → 200
	f.ncm.mu.Lock()
	f.ncm.searchErr = errors.New("ncm timeout")
	f.ncm.mu.Unlock()

	rec = f.do(http.MethodGet, "/api/v1/lyrics/search?q="+url.QueryEscape("晴天")+"&provider=ncm", f.requester, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("single provider error = %d, want 502", rec.Code)
	}
	rec = f.do(http.MethodGet, "/api/v1/lyrics/search?q="+url.QueryEscape("晴天")+"&provider=all", f.requester, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("aggregate tolerant search = %d, want 200", rec.Code)
	}
}

func TestUpdateAndDeleteLyricsWithAuditAndMappings(t *testing.T) {
	f := newLyricsTestFixture(t)
	f.ncm.Add(
		provider.Track{Ref: "ncm:186016", Title: "晴天", Artist: "周杰伦", DurationMs: 269000},
		provider.Lyrics{Type: "lrc", LRC: "[00:10.00]故事的小黄花", TLRC: "[00:10.00]Little yellow flower"},
	)
	f.bili.AddTrack(provider.Track{
		Ref: "bili:BV1edit", Title: "周杰伦 - 晴天 翻唱", Artist: "翻唱UP", DurationMs: 269000,
	})

	// 原生 LyricsProvider 拒绝写入与删除 → 400
	if rec := f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref": "ncm:186016", "mode": "none",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT native = %d, want 400", rec.Code)
	}
	if rec := f.do(http.MethodDelete, "/api/v1/lyrics?track_ref=ncm:186016", f.requester, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("DELETE native = %d, want 400", rec.Code)
	}

	// 无映射时调 offset → 404 not_found
	if rec := f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref": "bili:BV1edit", "mode": "offset", "offset_ms": 500,
	}); rec.Code != http.StatusNotFound {
		t.Fatalf("PUT offset without mapping = %d, want 404", rec.Code)
	}

	// 1. manual 绑定 + 初始偏移 500ms
	rec := f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref":         "bili:BV1edit",
		"mode":              "manual",
		"matched_track_ref": "ncm:186016",
		"offset_ms":         500,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT manual = %d: %s", rec.Code, rec.Body.String())
	}
	var res lyrics.Result
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decode manual: %v", err)
	}
	if res.Meta.Source != store.LyricsModeManual || res.Meta.OffsetMs != 500 || !strings.Contains(res.LRC, "[00:10.50]") {
		t.Fatalf("unexpected manual result: %+v", res)
	}

	// 2. offset 单独调整至 -300ms
	rec = f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref": "bili:BV1edit",
		"mode":      "offset",
		"offset_ms": -300,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT offset = %d: %s", rec.Code, rec.Body.String())
	}
	res = lyrics.Result{}
	_ = json.NewDecoder(rec.Body).Decode(&res)
	if res.Meta.OffsetMs != -300 || !strings.Contains(res.LRC, "[00:09.70]") {
		t.Fatalf("unexpected offset result: %+v", res)
	}

	// 3. custom 校验失败（无时间戳 / 非法）→ 400；合法 custom → 200
	if rec := f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref": "bili:BV1edit", "mode": "custom", "lrc": "纯文本无时间标签",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid custom LRC = %d, want 400", rec.Code)
	}
	rec = f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref": "bili:BV1edit",
		"mode":      "custom",
		"lrc":       "[00:05.00]自定义第一行",
		"tlrc":      "[00:05.00]Custom line 1",
		"offset_ms": 0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT custom = %d: %s", rec.Code, rec.Body.String())
	}
	res = lyrics.Result{}
	_ = json.NewDecoder(rec.Body).Decode(&res)
	if res.Meta.Source != store.LyricsModeCustom || res.LRC != "[00:05.00]自定义第一行" || res.TLRC != "[00:05.00]Custom line 1" {
		t.Fatalf("unexpected custom result: %+v", res)
	}

	// 4. none 标记纯音乐
	rec = f.do(http.MethodPut, "/api/v1/lyrics", f.requester, map[string]any{
		"track_ref": "bili:BV1edit",
		"mode":      "none",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT none = %d: %s", rec.Code, rec.Body.String())
	}
	res = lyrics.Result{}
	_ = json.NewDecoder(rec.Body).Decode(&res)
	if res.Meta.Source != store.LyricsModeNone || res.LRC != "" {
		t.Fatalf("unexpected none result: %+v", res)
	}

	// 管理员分页检索 mappings
	if rec := f.do(http.MethodGet, "/api/v1/lyrics/mappings?mode=invalid", f.admin, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("mappings invalid mode = %d, want 400", rec.Code)
	}
	rec = f.do(http.MethodGet, "/api/v1/lyrics/mappings?mode=none&q="+url.QueryEscape("晴天")+"&limit=10&offset=0", f.admin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET mappings = %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Mappings []store.LyricsMappingSummary `json:"mappings"`
		Total    int                          `json:"total"`
		Limit    int                          `json:"limit"`
		Offset   int                          `json:"offset"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode mappings: %v", err)
	}
	if listResp.Total != 1 || len(listResp.Mappings) != 1 || listResp.Mappings[0].SourceTrackRef != "bili:BV1edit" {
		t.Fatalf("unexpected mappings response: %+v", listResp)
	}

	// 5. DELETE rematch=true → 删除后立刻重新自动匹配返回 lyrics.Result
	rec = f.do(http.MethodDelete, "/api/v1/lyrics?track_ref=bili:BV1edit&rematch=true", f.requester, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE rematch=true = %d: %s", rec.Code, rec.Body.String())
	}
	res = lyrics.Result{}
	_ = json.NewDecoder(rec.Body).Decode(&res)
	if res.Meta.Source != store.LyricsModeAuto || res.Meta.MatchedTrackRef != "ncm:186016" {
		t.Fatalf("unexpected DELETE rematch result: %+v", res)
	}

	// 6. DELETE rematch=false → 仅删除返回 {ok:true, track_ref:...}
	rec = f.do(http.MethodDelete, "/api/v1/lyrics?track_ref=bili:BV1edit", f.requester, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE rematch=false = %d: %s", rec.Code, rec.Body.String())
	}
	var delResp struct {
		OK       bool   `json:"ok"`
		TrackRef string `json:"track_ref"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&delResp)
	if !delResp.OK || delResp.TrackRef != "bili:BV1edit" {
		t.Fatalf("unexpected DELETE response: %+v", delResp)
	}

	// 审计日志验证：确认写入了 lyrics.update 与 lyrics.delete
	audits, err := f.st.QueryAudit(context.Background(), store.AuditFilter{Target: "bili:BV1edit"}, 20, 0)
	if err != nil {
		t.Fatalf("QueryAudit: %v", err)
	}
	var updateCount, deleteCount int
	for _, a := range audits {
		if a.Target != "bili:BV1edit" {
			continue
		}
		if a.Action == "lyrics.update" {
			updateCount++
		}
		if a.Action == "lyrics.delete" {
			deleteCount++
		}
	}
	if updateCount != 4 || deleteCount != 2 {
		t.Fatalf("audit counts = (update:%d, delete:%d), want (4, 2)", updateCount, deleteCount)
	}
}
