package lyrics

import (
	"errors"
	"time"
)

const (
	// MaxCustomLRCBytes 限制自定义 LRC/TLRC 文本大小（256 KiB）。
	MaxCustomLRCBytes = 256 * 1024

	// MinOffsetMs / MaxOffsetMs 限制歌词时间偏移范围（±10 分钟）。
	MinOffsetMs int64 = -600_000
	MaxOffsetMs int64 = 600_000

	// DefaultMissTTL 自动匹配未命中时的负缓存默认有效期。
	DefaultMissTTL = 24 * time.Hour

	defaultSearchTimeout = 6 * time.Second
	defaultMatchTimeout  = 12 * time.Second
)

var (
	ErrNativeProvider      = errors.New("provider has native lyrics support")
	ErrInvalidRef          = errors.New("invalid track_ref")
	ErrInvalidLyrics       = errors.New("invalid lyrics content")
	ErrInvalidOffset       = errors.New("offset_ms out of range")
	ErrMappingNotFound     = errors.New("lyrics mapping not found")
	ErrNoLyricsAvailable   = errors.New("no lyrics available for track")
	ErrUnknownProvider     = errors.New("unknown provider")
	ErrUnsupportedProvider = errors.New("provider does not support lyrics")
)

// Meta 描述歌词来源、编辑权限与匹配元信息（与 REST 契约对齐）。
type Meta struct {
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

// Result 是服务端歌词查询与修改接口的统一返回结构。
type Result struct {
	Type string `json:"type"`
	LRC  string `json:"lrc"`
	TLRC string `json:"tlrc,omitempty"`
	Meta Meta   `json:"meta"`
}

// Candidate 是候选检索返回的曲目摘要；CoverURL 保持原始地址，由 httpapi 层改写为代理路径。
type Candidate struct {
	TrackRef   string `json:"track_ref"`
	Provider   string `json:"provider"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	CoverURL   string `json:"cover_url,omitempty"`
}

// ParsedQuery 是对来源曲目标题清洗后的检索词与结构化线索。
type ParsedQuery struct {
	Query        string
	Title        string
	Artist       string
	RawTitle     string
	ExtraQueries []string

	// ambiguousOrder 标记 Title/Artist 拆分来自无书名号分隔符（如 "A - B"），
	// 打分时允许尝试互换角色以兼容 "歌名 - 歌手" 与 "歌手 - 歌名"。
	ambiguousOrder bool
}
