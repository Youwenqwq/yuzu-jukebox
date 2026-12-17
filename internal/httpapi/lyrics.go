package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/youwenqwq/yuzu-jukebox/internal/auth"
	"github.com/youwenqwq/yuzu-jukebox/internal/lyrics"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider/local"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

// getLyrics 获取曲目歌词（原生 LyricsProvider 直接透传，非原生来源走映射库/自动匹配）。
func (s *Server) getLyrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRole(w, r, auth.RoleListener); !ok {
		return
	}
	ref := provider.TrackRef(strings.TrimSpace(r.URL.Query().Get("track_ref")))
	if ref == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "track_ref required")
		return
	}
	res, err := s.lyricsSvc.Get(r.Context(), ref)
	if err != nil {
		s.writeLyricsError(w, r, "fetch lyrics", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// searchLyrics 跨 LyricsProvider 检索歌词候选曲目（封面统一改写为服务端代理路径）。
func (s *Server) searchLyrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRole(w, r, auth.RoleRequester); !ok {
		return
	}
	qs := r.URL.Query()
	query := strings.TrimSpace(qs.Get("q"))
	trackRefRaw := strings.TrimSpace(qs.Get("track_ref"))
	provParam := strings.TrimSpace(qs.Get("provider"))

	limit := 15
	if raw := strings.TrimSpace(qs.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		if n > 30 {
			n = 30
		}
		limit = n
	}

	var (
		providers      []string
		searchProvider string
	)
	if provParam == "" || strings.EqualFold(provParam, "all") {
		providers = s.lyricsSvc.LyricsProviders()
		searchProvider = "all"
	} else {
		p, ok := s.reg.Get(provParam)
		if !ok {
			writeErr(w, http.StatusBadRequest, "bad_request", "unknown provider: "+provParam)
			return
		}
		if _, isLP := p.(provider.LyricsProvider); !isLP {
			writeErr(w, http.StatusBadRequest, "bad_request", "provider does not support lyrics: "+provParam)
			return
		}
		providers = []string{provParam}
		searchProvider = provParam
	}

	if query == "" && trackRefRaw == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "q or track_ref required")
		return
	}
	if query == "" {
		ref := provider.TrackRef(trackRefRaw)
		p, _, err := s.reg.ForRef(ref)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		tr, err := p.GetTrack(r.Context(), ref)
		if err != nil {
			if errors.Is(err, local.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not_found", "track not found")
				return
			}
			s.providerError(w, r, "fetch track metadata for lyrics search", err)
			return
		}
		query = lyrics.SuggestedQuery(tr)
	}

	candidates, err := s.lyricsSvc.SearchCandidates(r.Context(), query, searchProvider, limit)
	if err != nil {
		if errors.Is(err, lyrics.ErrUnknownProvider) || errors.Is(err, lyrics.ErrUnsupportedProvider) {
			writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		s.providerError(w, r, "search lyrics candidates", err)
		return
	}

	if providers == nil {
		providers = []string{}
	}
	if candidates == nil {
		candidates = []lyrics.Candidate{}
	}
	// 封面代理不变量：候选曲目封面一律改写为 /api/v1/cover/{ref}，不暴露上游原始 URL。
	for i := range candidates {
		if candidates[i].CoverURL != "" && !strings.HasPrefix(candidates[i].CoverURL, "/") {
			candidates[i].CoverURL = "/api/v1/cover/" + url.PathEscape(candidates[i].TrackRef)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":      query,
		"providers":  providers,
		"candidates": candidates,
	})
}

// updateLyrics 为非原生歌词来源写入手动绑定、自定义 LRC、纯音乐标记或时间偏移。
func (s *Server) updateLyrics(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireRole(w, r, auth.RoleRequester)
	if !ok {
		return
	}
	var body struct {
		TrackRef        string `json:"track_ref"`
		Mode            string `json:"mode"`
		MatchedTrackRef string `json:"matched_track_ref"`
		LRC             string `json:"lrc"`
		TLRC            string `json:"tlrc"`
		OffsetMs        *int64 `json:"offset_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
		return
	}
	ref := provider.TrackRef(strings.TrimSpace(body.TrackRef))
	if ref == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "track_ref required")
		return
	}

	var (
		res lyrics.Result
		err error
	)
	switch body.Mode {
	case "manual":
		targetRef := provider.TrackRef(strings.TrimSpace(body.MatchedTrackRef))
		if targetRef == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "matched_track_ref required for manual mode")
			return
		}
		var offset int64
		if body.OffsetMs != nil {
			offset = *body.OffsetMs
		}
		res, err = s.lyricsSvc.BindManual(r.Context(), ref, targetRef, offset, id.ID)
	case "custom":
		if strings.TrimSpace(body.LRC) == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "lrc required for custom mode")
			return
		}
		var offset int64
		if body.OffsetMs != nil {
			offset = *body.OffsetMs
		}
		res, err = s.lyricsSvc.SetCustom(r.Context(), ref, body.LRC, body.TLRC, offset, id.ID)
	case "none":
		res, err = s.lyricsSvc.MarkNone(r.Context(), ref, id.ID)
	case "offset":
		if body.OffsetMs == nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "offset_ms required for offset mode")
			return
		}
		res, err = s.lyricsSvc.SetOffset(r.Context(), ref, *body.OffsetMs, id.ID)
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid mode: must be manual, custom, none, or offset")
		return
	}
	if err != nil {
		s.writeLyricsError(w, r, "update lyrics", err)
		return
	}

	s.audit(r.Context(), id.ID, "lyrics.update", ref.String(), map[string]any{
		"mode":              body.Mode,
		"matched_track_ref": body.MatchedTrackRef,
		"offset_ms":         res.Meta.OffsetMs,
	})
	updatedAt := res.Meta.UpdatedAt
	if updatedAt == 0 {
		updatedAt = nowMs()
	}
	if s.rooms != nil {
		s.rooms.BroadcastLyricsChanged(ref.String(), updatedAt)
	}
	writeJSON(w, http.StatusOK, res)
}

// deleteLyrics 删除非原生来源的歌词映射，可选立即重新自动匹配（rematch=true）。
func (s *Server) deleteLyrics(w http.ResponseWriter, r *http.Request) {
	id, ok := s.requireRole(w, r, auth.RoleRequester)
	if !ok {
		return
	}
	qs := r.URL.Query()
	ref := provider.TrackRef(strings.TrimSpace(qs.Get("track_ref")))
	if ref == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "track_ref required")
		return
	}
	rematchRaw := strings.ToLower(strings.TrimSpace(qs.Get("rematch")))
	rematch := rematchRaw == "true" || rematchRaw == "1"

	res, err := s.lyricsSvc.Reset(r.Context(), ref, rematch)
	if err != nil {
		s.writeLyricsError(w, r, "delete lyrics", err)
		return
	}

	s.audit(r.Context(), id.ID, "lyrics.delete", ref.String(), map[string]any{
		"rematch": rematch,
	})
	updatedAt := nowMs()
	if rematch && res.Meta.UpdatedAt > 0 {
		updatedAt = res.Meta.UpdatedAt
	}
	if s.rooms != nil {
		s.rooms.BroadcastLyricsChanged(ref.String(), updatedAt)
	}
	if rematch {
		writeJSON(w, http.StatusOK, res)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"track_ref": ref.String(),
	})
}

// listLyricsMappings 管理员分页查询歌词映射表。
func (s *Server) listLyricsMappings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRole(w, r, auth.RoleMediaAdmin); !ok {
		return
	}
	qs := r.URL.Query()
	query := strings.TrimSpace(qs.Get("q"))
	mode := strings.TrimSpace(qs.Get("mode"))
	if mode != "" {
		switch mode {
		case store.LyricsModeAuto, store.LyricsModeManual, store.LyricsModeCustom, store.LyricsModeNone, store.LyricsModeMiss:
		default:
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid mode")
			return
		}
	}

	limit := 50
	if raw := strings.TrimSpace(qs.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}

	offset := 0
	if raw := strings.TrimSpace(qs.Get("offset")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
			return
		}
		offset = n
	}

	items, total, err := s.lyricsSvc.ListMappings(r.Context(), store.LyricsMappingFilter{
		Query:  query,
		Mode:   mode,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, "list lyrics mappings", err)
		return
	}
	if items == nil {
		items = []store.LyricsMappingSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mappings": items,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
	})
}

func (s *Server) writeLyricsError(w http.ResponseWriter, r *http.Request, action string, err error) {
	switch {
	case errors.Is(err, lyrics.ErrInvalidRef),
		errors.Is(err, lyrics.ErrUnknownProvider),
		errors.Is(err, lyrics.ErrNativeProvider),
		errors.Is(err, lyrics.ErrUnsupportedProvider),
		errors.Is(err, lyrics.ErrInvalidLyrics),
		errors.Is(err, lyrics.ErrInvalidOffset):
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, lyrics.ErrMappingNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, lyrics.ErrNoLyricsAvailable):
		s.providerError(w, r, action, err)
	default:
		s.internalError(w, r, action, err)
	}
}
