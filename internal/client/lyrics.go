package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// LyricsMeta 描述歌词来源、可编辑性与匹配元信息，对齐服务端 lyrics.Meta。
type LyricsMeta struct {
	Source            string `json:"source"`
	Editable          bool   `json:"editable"`
	OffsetMs          int64  `json:"offset_ms"`
	MatchedTrackRef   string `json:"matched_track_ref,omitempty"`
	MatchedProvider   string `json:"matched_provider,omitempty"`
	MatchedTitle      string `json:"matched_title,omitempty"`
	MatchedArtist     string `json:"matched_artist,omitempty"`
	MatchedDurationMs int64  `json:"matched_duration_ms,omitempty"`
	SuggestedQuery    string `json:"suggested_query,omitempty"`
	UpdatedBy         string `json:"updated_by,omitempty"`
	UpdatedAt         int64  `json:"updated_at,omitempty"`
}

// LyricsResponse 是 GET / PUT / DELETE(rematch=true) /api/v1/lyrics 的统一返回结构。
type LyricsResponse struct {
	Type string     `json:"type"`
	LRC  string     `json:"lrc"`
	TLRC string     `json:"tlrc,omitempty"`
	Meta LyricsMeta `json:"meta"`
}

// LyricsCandidate 是 GET /api/v1/lyrics/search 返回的单个候选曲目摘要。
type LyricsCandidate struct {
	TrackRef   string `json:"track_ref"`
	Provider   string `json:"provider"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	CoverURL   string `json:"cover_url,omitempty"`
}

// LyricsSearchResponse 是 GET /api/v1/lyrics/search 的响应结构。
type LyricsSearchResponse struct {
	Query      string            `json:"query"`
	Providers  []string          `json:"providers"`
	Candidates []LyricsCandidate `json:"candidates"`
}

// LyricsMappingSummary 是 GET /api/v1/lyrics/mappings 返回的轻量映射摘要（不含歌词正文）。
type LyricsMappingSummary struct {
	SourceTrackRef    string `json:"source_track_ref"`
	SourceTitle       string `json:"source_title"`
	SourceArtist      string `json:"source_artist"`
	Mode              string `json:"mode"`
	MatchedTrackRef   string `json:"matched_track_ref,omitempty"`
	MatchedProvider   string `json:"matched_provider,omitempty"`
	MatchedTitle      string `json:"matched_title,omitempty"`
	MatchedArtist     string `json:"matched_artist,omitempty"`
	MatchedDurationMs int64  `json:"matched_duration_ms,omitempty"`
	HasTLRC           bool   `json:"has_tlrc"`
	OffsetMs          int64  `json:"offset_ms"`
	UpdatedBy         string `json:"updated_by,omitempty"`
	UpdatedAt         int64  `json:"updated_at"`
	ExpiresAt         int64  `json:"expires_at,omitempty"`
}

// LyricsMappingsResponse 是 GET /api/v1/lyrics/mappings 的分页响应结构。
type LyricsMappingsResponse struct {
	Mappings []LyricsMappingSummary `json:"mappings"`
	Total    int                    `json:"total"`
	Limit    int                    `json:"limit"`
	Offset   int                    `json:"offset"`
}

// RESTGetLyrics 获取指定曲目的歌词与匹配元信息（GET /api/v1/lyrics）。
func RESTGetLyrics(ctx context.Context, server, token, trackRef string) (LyricsResponse, error) {
	q := url.Values{}
	q.Set("track_ref", trackRef)
	var out LyricsResponse
	err := restCall(ctx, server, http.MethodGet, "/api/v1/lyrics?"+q.Encode(), token, nil, &out)
	return out, err
}

// RESTSearchLyrics 跨 LyricsProvider 检索歌词候选曲目（GET /api/v1/lyrics/search）。
func RESTSearchLyrics(ctx context.Context, server, token, query, trackRef, provider string, limit int) (LyricsSearchResponse, error) {
	q := url.Values{}
	if query != "" {
		q.Set("q", query)
	}
	if trackRef != "" {
		q.Set("track_ref", trackRef)
	}
	if provider != "" {
		q.Set("provider", provider)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/lyrics/search"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out LyricsSearchResponse
	err := restCall(ctx, server, http.MethodGet, path, token, nil, &out)
	return out, err
}

// RESTBindLyrics 将非原生来源曲目人工绑定到指定歌词平台曲目（PUT /api/v1/lyrics, mode=manual）。
func RESTBindLyrics(ctx context.Context, server, token, trackRef, matchedTrackRef string, offsetMs int64) (LyricsResponse, error) {
	body := struct {
		TrackRef        string `json:"track_ref"`
		Mode            string `json:"mode"`
		MatchedTrackRef string `json:"matched_track_ref"`
		OffsetMs        int64  `json:"offset_ms"`
	}{
		TrackRef:        trackRef,
		Mode:            "manual",
		MatchedTrackRef: matchedTrackRef,
		OffsetMs:        offsetMs,
	}
	var out LyricsResponse
	err := restCall(ctx, server, http.MethodPut, "/api/v1/lyrics", token, body, &out)
	return out, err
}

// RESTSetCustomLyrics 为非原生来源曲目写入自定义 LRC / TLRC 文本与偏移（PUT /api/v1/lyrics, mode=custom）。
func RESTSetCustomLyrics(ctx context.Context, server, token, trackRef, lrc, tlrc string, offsetMs int64) (LyricsResponse, error) {
	body := struct {
		TrackRef string `json:"track_ref"`
		Mode     string `json:"mode"`
		LRC      string `json:"lrc"`
		TLRC     string `json:"tlrc,omitempty"`
		OffsetMs int64  `json:"offset_ms"`
	}{
		TrackRef: trackRef,
		Mode:     "custom",
		LRC:      lrc,
		TLRC:     tlrc,
		OffsetMs: offsetMs,
	}
	var out LyricsResponse
	err := restCall(ctx, server, http.MethodPut, "/api/v1/lyrics", token, body, &out)
	return out, err
}

// RESTMarkNoLyrics 将非原生来源曲目标记为无歌词/纯音乐（PUT /api/v1/lyrics, mode=none）。
func RESTMarkNoLyrics(ctx context.Context, server, token, trackRef string) (LyricsResponse, error) {
	body := struct {
		TrackRef string `json:"track_ref"`
		Mode     string `json:"mode"`
	}{
		TrackRef: trackRef,
		Mode:     "none",
	}
	var out LyricsResponse
	err := restCall(ctx, server, http.MethodPut, "/api/v1/lyrics", token, body, &out)
	return out, err
}

// RESTSetLyricsOffset 调整已有可用歌词映射的时间轴偏移（PUT /api/v1/lyrics, mode=offset）。
func RESTSetLyricsOffset(ctx context.Context, server, token, trackRef string, offsetMs int64) (LyricsResponse, error) {
	body := struct {
		TrackRef string `json:"track_ref"`
		Mode     string `json:"mode"`
		OffsetMs int64  `json:"offset_ms"`
	}{
		TrackRef: trackRef,
		Mode:     "offset",
		OffsetMs: offsetMs,
	}
	var out LyricsResponse
	err := restCall(ctx, server, http.MethodPut, "/api/v1/lyrics", token, body, &out)
	return out, err
}

// RESTResetLyrics 删除非原生来源曲目的歌词映射（DELETE /api/v1/lyrics）。
// 当 rematch=true 时服务端立即重新自动匹配并返回新的 LyricsResponse；
// 当 rematch=false 时返回 nil。
func RESTResetLyrics(ctx context.Context, server, token, trackRef string, rematch bool) (*LyricsResponse, error) {
	q := url.Values{}
	q.Set("track_ref", trackRef)
	if rematch {
		q.Set("rematch", "true")
	}
	path := "/api/v1/lyrics?" + q.Encode()
	if rematch {
		var out LyricsResponse
		if err := restCall(ctx, server, http.MethodDelete, path, token, nil, &out); err != nil {
			return nil, err
		}
		return &out, nil
	}
	var ack struct {
		OK       bool   `json:"ok"`
		TrackRef string `json:"track_ref"`
	}
	if err := restCall(ctx, server, http.MethodDelete, path, token, nil, &ack); err != nil {
		return nil, err
	}
	return nil, nil
}

// RESTListLyricsMappings 管理员分页查询全站歌词映射摘要（GET /api/v1/lyrics/mappings）。
func RESTListLyricsMappings(ctx context.Context, server, token, query, mode string, limit, offset int) (LyricsMappingsResponse, error) {
	q := url.Values{}
	if query != "" {
		q.Set("q", query)
	}
	if mode != "" {
		q.Set("mode", mode)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	path := "/api/v1/lyrics/mappings"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out LyricsMappingsResponse
	err := restCall(ctx, server, http.MethodGet, path, token, nil, &out)
	return out, err
}
