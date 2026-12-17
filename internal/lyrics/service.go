package lyrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

// Option 配置 lyrics.Service 的可选参数。
type Option func(*Service)

// WithMissTTL 配置自动匹配失败后的负缓存 TTL（默认 24 小时）。
func WithMissTTL(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.missTTL = d
		}
	}
}

// WithNow 注入时钟函数（用于单元测试控制 TTL 过期与时间戳）。
func WithNow(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.now = fn
		}
	}
}

// WithLogger 注入日志器。
func WithLogger(l *slog.Logger) Option {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// Service 提供跨平台歌词查询、自动匹配、持久化映射管理与时间偏移处理能力。
type Service struct {
	store   *store.Store
	reg     *provider.Registry
	missTTL time.Duration
	now     func() time.Time
	logger  *slog.Logger
	flights flightGroup[Result]
}

// NewService 创建歌词服务实例。
func NewService(st *store.Store, reg *provider.Registry, opts ...Option) *Service {
	s := &Service{
		store:   st,
		reg:     reg,
		missTTL: DefaultMissTTL,
		now:     time.Now,
		logger:  slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Service) nowMs() int64 {
	return s.now().UnixMilli()
}

// LyricsProviders 返回当前已注册且实现了 provider.LyricsProvider 的 provider ID 列表，
// 按优先级排序：ncm > qq > 其余按 ID 字典序。
func (s *Service) LyricsProviders() []string {
	provs := s.lyricsProviderInstances()
	ids := make([]string, len(provs))
	for i, p := range provs {
		ids[i] = p.ID()
	}
	return ids
}

func (s *Service) lyricsProviderInstances() []provider.Provider {
	if s.reg == nil {
		return nil
	}
	all := s.reg.All()
	out := make([]provider.Provider, 0, len(all))
	for _, p := range all {
		if _, ok := p.(provider.LyricsProvider); ok {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return compareProviderPriority(out[i].ID(), out[j].ID()) < 0
	})
	return out
}

func (s *Service) resolveNonNativeProvider(ref provider.TrackRef) (provider.Provider, error) {
	pid, _, err := ref.Split()
	if err != nil {
		return nil, ErrInvalidRef
	}
	if s.reg == nil {
		return nil, ErrUnknownProvider
	}
	p, ok := s.reg.Get(pid)
	if !ok {
		return nil, ErrUnknownProvider
	}
	if _, isNative := p.(provider.LyricsProvider); isNative {
		return nil, ErrNativeProvider
	}
	return p, nil
}

// Get 获取指定曲目的歌词：
//   - 原生支持 LyricsProvider 的来源（如 ncm / qq）直接透传，不读不写映射表；
//   - 非原生来源（如 bili / local）优先读持久化映射，未命中或 miss 过期时触发受 singleflight 保护的自动匹配。
func (s *Service) Get(ctx context.Context, ref provider.TrackRef) (Result, error) {
	pid, _, err := ref.Split()
	if err != nil {
		return Result{}, ErrInvalidRef
	}
	if s.reg == nil {
		return Result{}, ErrUnknownProvider
	}
	p, ok := s.reg.Get(pid)
	if !ok {
		return Result{}, ErrUnknownProvider
	}

	// 1. 原生 LyricsProvider 直接透传
	if lp, isNative := p.(provider.LyricsProvider); isNative {
		lyr, err := lp.Lyrics(ctx, ref)
		if err != nil {
			return Result{}, fmt.Errorf("%w: %v", ErrNoLyricsAvailable, err)
		}
		if strings.TrimSpace(lyr.LRC) == "" {
			return Result{}, ErrNoLyricsAvailable
		}
		lyrType := lyr.Type
		if lyrType == "" {
			lyrType = "lrc"
		}
		return Result{
			Type: lyrType,
			LRC:  lyr.LRC,
			TLRC: lyr.TLRC,
			Meta: Meta{
				Source:   "native",
				Editable: false,
				OffsetMs: 0,
			},
		}, nil
	}

	// 2. 非原生来源：先查持久化映射
	if res, hit, err := s.lookupValidMapping(ctx, ref); err != nil {
		return Result{}, err
	} else if hit {
		return res, nil
	}

	// 3. 受 singleflight 保护的自动匹配与回填
	baseCtx := context.WithoutCancel(ctx)
	return s.flights.Do(ctx, string(ref), func() (Result, error) {
		matchCtx, cancel := context.WithTimeout(baseCtx, defaultMatchTimeout)
		defer cancel()
		return s.autoMatchAndStore(matchCtx, p, ref, nil)
	})
}

// Prewarm 后台异步预热入口（供播放准备/切歌时调用）。
// 若来源为原生 provider 或已有未过期映射则直接返回；否则在后台触发一次受 singleflight 保护的自动匹配。
func (s *Service) Prewarm(ctx context.Context, track provider.Track) {
	if ctx == nil {
		ctx = context.Background()
	}
	p, err := s.resolveNonNativeProvider(track.Ref)
	if err != nil {
		return
	}
	if _, hit, err := s.lookupValidMapping(ctx, track.Ref); err == nil && hit {
		return
	}

	trCopy := track
	go func() {
		prewarmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultMatchTimeout)
		defer cancel()
		_, _ = s.flights.Do(prewarmCtx, string(trCopy.Ref), func() (Result, error) {
			return s.autoMatchAndStore(prewarmCtx, p, trCopy.Ref, &trCopy)
		})
	}()
}

// lookupValidMapping 查询数据库映射，若命中有效记录（含未过期 miss）则返回 (Result, true, nil)。
func (s *Service) lookupValidMapping(ctx context.Context, ref provider.TrackRef) (Result, bool, error) {
	m, err := s.store.GetLyricsMapping(ctx, string(ref))
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	if m.Mode == store.LyricsModeMiss {
		if m.ExpiresAt > 0 && s.nowMs() < m.ExpiresAt {
			return s.resultFromMapping(m, suggestedFromMapping(m)), true, nil
		}
		// miss 负缓存已过期，允许重新自动匹配
		return Result{}, false, nil
	}
	return s.resultFromMapping(m, suggestedFromMapping(m)), true, nil
}

func (s *Service) autoMatchAndStore(ctx context.Context, p provider.Provider, ref provider.TrackRef, hint *provider.Track) (Result, error) {
	// 进入 singleflight 后二次检查 DB，避免刚刚完成的请求重复触发搜索。
	if res, hit, err := s.lookupValidMapping(ctx, ref); err != nil {
		return Result{}, err
	} else if hit {
		return res, nil
	}

	var track provider.Track
	if hint != nil && strings.TrimSpace(hint.Title) != "" {
		track = *hint
	} else {
		var err error
		track, err = p.GetTrack(ctx, ref)
		if err != nil {
			return Result{}, err
		}
	}

	pq := CleanQuery(track)
	suggested := SuggestedQuery(track)
	nowMs := s.nowMs()

	var m store.LyricsMapping
	if best, ok := s.matchAuto(ctx, track, pq); ok {
		m = store.LyricsMapping{
			SourceTrackRef:    string(ref),
			SourceTitle:       track.Title,
			SourceArtist:      track.Artist,
			Mode:              store.LyricsModeAuto,
			MatchedTrackRef:   string(best.track.Ref),
			MatchedProvider:   best.providerID,
			MatchedTitle:      best.track.Title,
			MatchedArtist:     best.track.Artist,
			MatchedDurationMs: best.track.DurationMs,
			LRC:               best.lyrics.LRC,
			TLRC:              best.lyrics.TLRC,
			OffsetMs:          0,
			UpdatedBy:         "",
			UpdatedAt:         nowMs,
			ExpiresAt:         0,
		}
	} else {
		m = store.LyricsMapping{
			SourceTrackRef: string(ref),
			SourceTitle:    track.Title,
			SourceArtist:   track.Artist,
			Mode:           store.LyricsModeMiss,
			UpdatedAt:      nowMs,
			ExpiresAt:      nowMs + s.missTTL.Milliseconds(),
		}
	}

	// 落库前二次检查，防止并发人工写操作（manual/custom/none）被飞行中的自动匹配覆盖。
	if existing, err := s.store.GetLyricsMapping(ctx, string(ref)); err == nil {
		if existing.Mode == store.LyricsModeManual || existing.Mode == store.LyricsModeCustom || existing.Mode == store.LyricsModeNone {
			return s.resultFromMapping(existing, suggested), nil
		}
	}

	if err := s.store.UpsertLyricsMapping(ctx, m); err != nil {
		return Result{}, err
	}
	return s.resultFromMapping(m, suggested), nil
}

// SearchCandidates 在实现 LyricsProvider 的 provider 中检索候选曲目。
// providerID 为空或 "all"（忽略大小写）时聚合所有已注册 LyricsProvider；否则只查指定 provider。
func (s *Service) SearchCandidates(ctx context.Context, query string, providerID string, limit int) ([]Candidate, error) {
	query = strings.TrimSpace(query)
	providerID = strings.TrimSpace(providerID)
	isAll := providerID == "" || strings.EqualFold(providerID, "all")
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}

	var targets []provider.Provider
	if !isAll {
		if s.reg == nil {
			return nil, ErrUnknownProvider
		}
		p, ok := s.reg.Get(providerID)
		if !ok {
			return nil, ErrUnknownProvider
		}
		if _, isLP := p.(provider.LyricsProvider); !isLP {
			return nil, ErrUnsupportedProvider
		}
		if query == "" {
			return []Candidate{}, nil
		}
		targets = []provider.Provider{p}
	} else {
		if query == "" {
			return []Candidate{}, nil
		}
		targets = s.lyricsProviderInstances()
		if len(targets) == 0 {
			return []Candidate{}, nil
		}
	}

	type provRes struct {
		tracks []provider.Track
		err    error
	}
	results := make([]provRes, len(targets))
	var wg sync.WaitGroup
	for i, p := range targets {
		wg.Add(1)
		go func(idx int, prov provider.Provider) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
			defer cancel()
			tracks, err := prov.Search(pctx, query, limit, 0)
			results[idx] = provRes{tracks: tracks, err: err}
		}(i, p)
	}
	wg.Wait()

	// 指定单一 provider 时直接透传错误；聚合搜索时单源失败容错忽略。
	if !isAll && results[0].err != nil {
		return nil, results[0].err
	}

	seen := make(map[provider.TrackRef]struct{})
	out := make([]Candidate, 0, limit)

	// 按 provider 优先级轮询交错合并，既保留各 provider 内部相关性顺序，又兼顾多源覆盖并严格受 limit 约束。
	maxRows := 0
	for _, r := range results {
		if r.err != nil {
			if s.logger != nil {
				s.logger.Debug("lyrics candidate search provider error", "err", r.err)
			}
			continue
		}
		if len(r.tracks) > maxRows {
			maxRows = len(r.tracks)
		}
	}

	for row := 0; row < maxRows && len(out) < limit; row++ {
		for _, r := range results {
			if r.err != nil || row >= len(r.tracks) {
				continue
			}
			tr := r.tracks[row]
			if _, dup := seen[tr.Ref]; dup {
				continue
			}
			seen[tr.Ref] = struct{}{}
			pid, _, _ := tr.Ref.Split()
			out = append(out, Candidate{
				TrackRef:   string(tr.Ref),
				Provider:   pid,
				Title:      tr.Title,
				Artist:     tr.Artist,
				Album:      tr.Album,
				DurationMs: tr.DurationMs,
				CoverURL:   tr.CoverURL,
			})
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// BindManual 将非原生来源曲目人工绑定到目标 LyricsProvider 曲目并拉取快照持久化，
// 同时支持设置初始时间偏移 offsetMs。
func (s *Service) BindManual(ctx context.Context, sourceRef, targetRef provider.TrackRef, offsetMs int64, updatedBy string) (Result, error) {
	sourceProv, err := s.resolveNonNativeProvider(sourceRef)
	if err != nil {
		return Result{}, err
	}
	if err := ValidateOffset(offsetMs); err != nil {
		return Result{}, err
	}
	targetPID, _, err := targetRef.Split()
	if err != nil {
		return Result{}, ErrInvalidRef
	}
	targetProv, ok := s.reg.Get(targetPID)
	if !ok {
		return Result{}, ErrUnknownProvider
	}
	targetLP, isLP := targetProv.(provider.LyricsProvider)
	if !isLP {
		return Result{}, ErrUnsupportedProvider
	}

	lyr, err := targetLP.Lyrics(ctx, targetRef)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrNoLyricsAvailable, err)
	}
	if ValidateLRC(lyr.LRC) != nil {
		return Result{}, ErrNoLyricsAvailable
	}

	var targetTrack provider.Track
	if tr, trErr := targetProv.GetTrack(ctx, targetRef); trErr == nil {
		targetTrack = tr
	}

	srcTitle, srcArtist, suggested := s.resolveSourceMetadata(ctx, sourceProv, sourceRef)
	m := store.LyricsMapping{
		SourceTrackRef:    string(sourceRef),
		SourceTitle:       srcTitle,
		SourceArtist:      srcArtist,
		Mode:              store.LyricsModeManual,
		MatchedTrackRef:   string(targetRef),
		MatchedProvider:   targetPID,
		MatchedTitle:      targetTrack.Title,
		MatchedArtist:     targetTrack.Artist,
		MatchedDurationMs: targetTrack.DurationMs,
		LRC:               lyr.LRC,
		TLRC:              lyr.TLRC,
		OffsetMs:          offsetMs,
		UpdatedBy:         updatedBy,
		UpdatedAt:         s.nowMs(),
		ExpiresAt:         0,
	}
	if err := s.store.UpsertLyricsMapping(ctx, m); err != nil {
		return Result{}, err
	}
	return s.resultFromMapping(m, suggested), nil
}

// SetCustom 为非原生来源曲目写入用户自定义 LRC / TLRC 文本与初始偏移。
func (s *Service) SetCustom(ctx context.Context, sourceRef provider.TrackRef, lrc, tlrc string, offsetMs int64, updatedBy string) (Result, error) {
	sourceProv, err := s.resolveNonNativeProvider(sourceRef)
	if err != nil {
		return Result{}, err
	}
	if err := ValidateLRC(lrc); err != nil {
		return Result{}, err
	}
	if err := ValidateOptionalTLRC(tlrc); err != nil {
		return Result{}, err
	}
	if err := ValidateOffset(offsetMs); err != nil {
		return Result{}, err
	}

	srcTitle, srcArtist, suggested := s.resolveSourceMetadata(ctx, sourceProv, sourceRef)
	m := store.LyricsMapping{
		SourceTrackRef: string(sourceRef),
		SourceTitle:    srcTitle,
		SourceArtist:   srcArtist,
		Mode:           store.LyricsModeCustom,
		LRC:            lrc,
		TLRC:           tlrc,
		OffsetMs:       offsetMs,
		UpdatedBy:      updatedBy,
		UpdatedAt:      s.nowMs(),
		ExpiresAt:      0,
	}
	if err := s.store.UpsertLyricsMapping(ctx, m); err != nil {
		return Result{}, err
	}
	return s.resultFromMapping(m, suggested), nil
}

// MarkNone 将非原生来源曲目标记为“纯音乐/无歌词”（mode = none），永久阻止后续自动匹配。
func (s *Service) MarkNone(ctx context.Context, sourceRef provider.TrackRef, updatedBy string) (Result, error) {
	sourceProv, err := s.resolveNonNativeProvider(sourceRef)
	if err != nil {
		return Result{}, err
	}

	srcTitle, srcArtist, suggested := s.resolveSourceMetadata(ctx, sourceProv, sourceRef)
	m := store.LyricsMapping{
		SourceTrackRef: string(sourceRef),
		SourceTitle:    srcTitle,
		SourceArtist:   srcArtist,
		Mode:           store.LyricsModeNone,
		UpdatedBy:      updatedBy,
		UpdatedAt:      s.nowMs(),
		ExpiresAt:      0,
	}
	if err := s.store.UpsertLyricsMapping(ctx, m); err != nil {
		return Result{}, err
	}
	return s.resultFromMapping(m, suggested), nil
}

// SetOffset 更新已有可用歌词映射（auto / manual / custom）的时间轴偏移并返回偏移后的结果。
func (s *Service) SetOffset(ctx context.Context, sourceRef provider.TrackRef, offsetMs int64, updatedBy string) (Result, error) {
	if _, err := s.resolveNonNativeProvider(sourceRef); err != nil {
		return Result{}, err
	}
	if err := ValidateOffset(offsetMs); err != nil {
		return Result{}, err
	}

	if err := s.store.UpdateLyricsOffset(ctx, string(sourceRef), offsetMs, updatedBy, s.nowMs()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Result{}, ErrMappingNotFound
		}
		return Result{}, err
	}
	m, err := s.store.GetLyricsMapping(ctx, string(sourceRef))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Result{}, ErrMappingNotFound
		}
		return Result{}, err
	}
	return s.resultFromMapping(m, suggestedFromMapping(m)), nil
}

// Reset 删除非原生来源曲目的映射记录；若 rematch=true 则立即触发新一轮自动匹配并返回结果。
func (s *Service) Reset(ctx context.Context, sourceRef provider.TrackRef, rematch bool) (Result, error) {
	sourceProv, err := s.resolveNonNativeProvider(sourceRef)
	if err != nil {
		return Result{}, err
	}
	if err := s.store.DeleteLyricsMapping(ctx, string(sourceRef)); err != nil {
		return Result{}, err
	}
	if rematch {
		return s.Get(ctx, sourceRef)
	}

	_, _, suggested := s.resolveSourceMetadata(ctx, sourceProv, sourceRef)
	return Result{
		Type: "none",
		Meta: Meta{
			Source:         "unmatched",
			Editable:       true,
			SuggestedQuery: suggested,
		},
	}, nil
}

// ListMappings 分页查询所有歌词映射摘要（不含大体积歌词正文）。
func (s *Service) ListMappings(ctx context.Context, filter store.LyricsMappingFilter) ([]store.LyricsMappingSummary, int, error) {
	return s.store.ListLyricsMappings(ctx, filter)
}

func (s *Service) resolveSourceMetadata(ctx context.Context, sourceProv provider.Provider, sourceRef provider.TrackRef) (title, artist, suggested string) {
	if tr, err := sourceProv.GetTrack(ctx, sourceRef); err == nil {
		return tr.Title, tr.Artist, SuggestedQuery(tr)
	}
	if existing, err := s.store.GetLyricsMapping(ctx, string(sourceRef)); err == nil {
		return existing.SourceTitle, existing.SourceArtist, suggestedFromMapping(existing)
	}
	return "", "", ""
}

func suggestedFromMapping(m store.LyricsMapping) string {
	if strings.TrimSpace(m.SourceTitle) == "" {
		return ""
	}
	return SuggestedQuery(provider.Track{
		Ref:    provider.TrackRef(m.SourceTrackRef),
		Title:  m.SourceTitle,
		Artist: m.SourceArtist,
	})
}

func (s *Service) resultFromMapping(m store.LyricsMapping, suggested string) Result {
	res := Result{
		Meta: Meta{
			Editable:          true,
			OffsetMs:          m.OffsetMs,
			MatchedTrackRef:   m.MatchedTrackRef,
			MatchedProvider:   m.MatchedProvider,
			MatchedTitle:      m.MatchedTitle,
			MatchedArtist:     m.MatchedArtist,
			MatchedDurationMs: m.MatchedDurationMs,
			SuggestedQuery:    suggested,
			UpdatedBy:         m.UpdatedBy,
			UpdatedAt:         m.UpdatedAt,
		},
	}
	switch m.Mode {
	case store.LyricsModeAuto, store.LyricsModeManual, store.LyricsModeCustom:
		res.Type = "lrc"
		res.Meta.Source = m.Mode
		res.LRC = ShiftLRC(m.LRC, m.OffsetMs)
		res.TLRC = ShiftLRC(m.TLRC, m.OffsetMs)
	case store.LyricsModeNone:
		res.Type = "none"
		res.Meta.Source = "none"
	default:
		// store.LyricsModeMiss（及其他未命中状态）统一对外暴露为 Type="none" + Source="unmatched"
		res.Type = "none"
		res.Meta.Source = "unmatched"
	}
	return res
}
