package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

const (
	LyricsModeAuto   = "auto"
	LyricsModeManual = "manual"
	LyricsModeCustom = "custom"
	LyricsModeNone   = "none"
	LyricsModeMiss   = "miss"
)

// LyricsMapping 表示一条持久化歌词映射记录（面向无原生歌词能力的来源曲目）。
type LyricsMapping struct {
	SourceTrackRef    string
	SourceTitle       string
	SourceArtist      string
	Mode              string
	MatchedTrackRef   string
	MatchedProvider   string
	MatchedTitle      string
	MatchedArtist     string
	MatchedDurationMs int64
	LRC               string
	TLRC              string
	OffsetMs          int64
	UpdatedBy         string
	UpdatedAt         int64
	ExpiresAt         int64
}

// LyricsMappingSummary 是列表查询返回的轻量摘要，不拉取大块 lrc/tlrc 正文，
// 仅通过 HasTLRC 指示是否存在翻译歌词。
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

// LyricsMappingFilter 定义歌词映射列表的筛选与分页参数。
type LyricsMappingFilter struct {
	Query  string
	Mode   string
	Limit  int
	Offset int
}

func isValidLyricsMode(mode string) bool {
	switch mode {
	case LyricsModeAuto, LyricsModeManual, LyricsModeCustom, LyricsModeNone, LyricsModeMiss:
		return true
	default:
		return false
	}
}

// GetLyricsMapping 按完整 source_track_ref 读取歌词映射；未找到时返回 sql.ErrNoRows。
func (s *Store) GetLyricsMapping(ctx context.Context, sourceTrackRef string) (LyricsMapping, error) {
	var m LyricsMapping
	err := s.db.QueryRowContext(ctx,
		`SELECT source_track_ref, source_title, source_artist, mode,
		        matched_track_ref, matched_provider, matched_title, matched_artist, matched_duration_ms,
		        lrc, tlrc, offset_ms, updated_by, updated_at, expires_at
		 FROM track_lyrics_mappings
		 WHERE source_track_ref = ?`,
		sourceTrackRef,
	).Scan(
		&m.SourceTrackRef, &m.SourceTitle, &m.SourceArtist, &m.Mode,
		&m.MatchedTrackRef, &m.MatchedProvider, &m.MatchedTitle, &m.MatchedArtist, &m.MatchedDurationMs,
		&m.LRC, &m.TLRC, &m.OffsetMs, &m.UpdatedBy, &m.UpdatedAt, &m.ExpiresAt,
	)
	if err != nil {
		return LyricsMapping{}, err
	}
	return m, nil
}

// UpsertLyricsMapping 插入或覆盖一条歌词映射记录。
func (s *Store) UpsertLyricsMapping(ctx context.Context, m LyricsMapping) error {
	if strings.TrimSpace(m.SourceTrackRef) == "" {
		return fmt.Errorf("source_track_ref is required")
	}
	if !isValidLyricsMode(m.Mode) {
		return fmt.Errorf("invalid lyrics mode %q", m.Mode)
	}
	if m.UpdatedAt == 0 {
		m.UpdatedAt = nowMs()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO track_lyrics_mappings (
			source_track_ref, source_title, source_artist, mode,
			matched_track_ref, matched_provider, matched_title, matched_artist, matched_duration_ms,
			lrc, tlrc, offset_ms, updated_by, updated_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(source_track_ref) DO UPDATE SET
			source_title        = excluded.source_title,
			source_artist       = excluded.source_artist,
			mode                = excluded.mode,
			matched_track_ref   = excluded.matched_track_ref,
			matched_provider    = excluded.matched_provider,
			matched_title       = excluded.matched_title,
			matched_artist      = excluded.matched_artist,
			matched_duration_ms = excluded.matched_duration_ms,
			lrc                 = excluded.lrc,
			tlrc                = excluded.tlrc,
			offset_ms           = excluded.offset_ms,
			updated_by          = excluded.updated_by,
			updated_at          = excluded.updated_at,
			expires_at          = excluded.expires_at`,
		m.SourceTrackRef, m.SourceTitle, m.SourceArtist, m.Mode,
		m.MatchedTrackRef, m.MatchedProvider, m.MatchedTitle, m.MatchedArtist, m.MatchedDurationMs,
		m.LRC, m.TLRC, m.OffsetMs, m.UpdatedBy, m.UpdatedAt, m.ExpiresAt,
	)
	return err
}

// UpdateLyricsOffset 仅更新 mode IN ('auto', 'manual', 'custom') 记录的时间偏移量；
// 记录不存在或 mode 不允许调整偏移时返回 sql.ErrNoRows。
func (s *Store) UpdateLyricsOffset(ctx context.Context, sourceTrackRef string, offsetMs int64, updatedBy string, updatedAt int64) error {
	if updatedAt == 0 {
		updatedAt = nowMs()
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE track_lyrics_mappings
		 SET offset_ms = ?, updated_by = ?, updated_at = ?
		 WHERE source_track_ref = ? AND mode IN ('auto', 'manual', 'custom')`,
		offsetMs, updatedBy, updatedAt, sourceTrackRef,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteLyricsMapping 按 source_track_ref 删除映射记录。
// 语义为幂等删除：目标不存在时不返回错误。
func (s *Store) DeleteLyricsMapping(ctx context.Context, sourceTrackRef string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM track_lyrics_mappings WHERE source_track_ref = ?`,
		sourceTrackRef,
	)
	return err
}

// escapeLikePattern 转义 SQLite LIKE 通配符，配合 ESCAPE '\' 使用。
func escapeLikePattern(q string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	)
	return r.Replace(q)
}

// ListLyricsMappings 分页列出歌词映射摘要（按 updated_at DESC 排序，返回当前页与总数）。
// 不拉取 lrc/tlrc 正文，仅返回 HasTLRC（tlrc != ”）。
// limit <= 0 默认 50，上限 200。
func (s *Store) ListLyricsMappings(ctx context.Context, filter LyricsMappingFilter) ([]LyricsMappingSummary, int, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	var conds []string
	var args []any

	if mode := strings.TrimSpace(filter.Mode); mode != "" {
		conds = append(conds, "mode = ?")
		args = append(args, mode)
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		like := "%" + escapeLikePattern(strings.ToLower(q)) + "%"
		conds = append(conds, `(
			LOWER(source_track_ref) LIKE ? ESCAPE '\' OR
			LOWER(source_title) LIKE ? ESCAPE '\' OR
			LOWER(source_artist) LIKE ? ESCAPE '\' OR
			LOWER(matched_title) LIKE ? ESCAPE '\' OR
			LOWER(matched_artist) LIKE ? ESCAPE '\' OR
			LOWER(matched_track_ref) LIKE ? ESCAPE '\'
		)`)
		args = append(args, like, like, like, like, like, like)
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM track_lyrics_mappings`+whereClause,
		args...,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT source_track_ref, source_title, source_artist, mode,
		        matched_track_ref, matched_provider, matched_title, matched_artist, matched_duration_ms,
		        (tlrc != ''), offset_ms, updated_by, updated_at, expires_at
		 FROM track_lyrics_mappings`+whereClause+`
		 ORDER BY updated_at DESC, source_track_ref ASC
		 LIMIT ? OFFSET ?`,
		queryArgs...,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]LyricsMappingSummary, 0)
	for rows.Next() {
		var item LyricsMappingSummary
		if err := rows.Scan(
			&item.SourceTrackRef, &item.SourceTitle, &item.SourceArtist, &item.Mode,
			&item.MatchedTrackRef, &item.MatchedProvider, &item.MatchedTitle, &item.MatchedArtist, &item.MatchedDurationMs,
			&item.HasTLRC, &item.OffsetMs, &item.UpdatedBy, &item.UpdatedAt, &item.ExpiresAt,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}
