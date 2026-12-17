-- +goose Up
CREATE TABLE IF NOT EXISTS track_lyrics_mappings (
    source_track_ref    TEXT PRIMARY KEY,
    source_title        TEXT NOT NULL DEFAULT '',
    source_artist       TEXT NOT NULL DEFAULT '',
    mode                TEXT NOT NULL CHECK (mode IN ('auto', 'manual', 'custom', 'none', 'miss')),
    matched_track_ref   TEXT NOT NULL DEFAULT '',
    matched_provider    TEXT NOT NULL DEFAULT '',
    matched_title       TEXT NOT NULL DEFAULT '',
    matched_artist      TEXT NOT NULL DEFAULT '',
    matched_duration_ms INTEGER NOT NULL DEFAULT 0,
    lrc                 TEXT NOT NULL DEFAULT '',
    tlrc                TEXT NOT NULL DEFAULT '',
    offset_ms           INTEGER NOT NULL DEFAULT 0,
    updated_by          TEXT NOT NULL DEFAULT '',
    updated_at          INTEGER NOT NULL,
    expires_at          INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_track_lyrics_mappings_mode_updated
    ON track_lyrics_mappings (mode, updated_at DESC);

CREATE INDEX IF NOT EXISTS idx_track_lyrics_mappings_updated
    ON track_lyrics_mappings (updated_at DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_track_lyrics_mappings_updated;
DROP INDEX IF EXISTS idx_track_lyrics_mappings_mode_updated;
DROP TABLE IF EXISTS track_lyrics_mappings;
