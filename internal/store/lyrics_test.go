package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

func openTestLyricsStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "lyrics.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMigration0034UpAndDown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migrate0034.db")
	st, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 验证表与两个索引存在
	for _, want := range []struct {
		kind string
		name string
	}{
		{"table", "track_lyrics_mappings"},
		{"index", "idx_track_lyrics_mappings_mode_updated"},
		{"index", "idx_track_lyrics_mappings_updated"},
	} {
		var count int
		if err := st.DB().QueryRow(
			`SELECT COUNT(*) FROM sqlite_schema WHERE type = ? AND name = ?`,
			want.kind, want.name,
		).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("%s %q count = %d, want 1", want.kind, want.name, count)
		}
	}

	// 回滚 0034 并验证表与索引均被清理
	goose.SetBaseFS(migrationsFS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(st.DB(), "migrations", 33); err != nil {
		t.Fatalf("goose DownTo 33: %v", err)
	}
	var remaining int
	if err := st.DB().QueryRow(
		`SELECT COUNT(*) FROM sqlite_schema WHERE name LIKE '%track_lyrics_mappings%'`,
	).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("expected 0 track_lyrics_mappings schema objects after rollback, got %d", remaining)
	}

	// 再次升级应幂等成功
	if err := goose.Up(st.DB(), "migrations"); err != nil {
		t.Fatalf("goose re-Up: %v", err)
	}
}

func TestLyricsMappingCRUD(t *testing.T) {
	st := openTestLyricsStore(t)
	ctx := context.Background()

	// 未找到返回 sql.ErrNoRows
	if _, err := st.GetLyricsMapping(ctx, "bili:BV1xx?p=2"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetLyricsMapping missing = %v, want sql.ErrNoRows", err)
	}

	// 非法 mode 被拒绝
	if err := st.UpsertLyricsMapping(ctx, LyricsMapping{
		SourceTrackRef: "bili:BV1xx?p=2",
		Mode:           "invalid",
	}); err == nil {
		t.Fatal("expected error for invalid mode")
	}

	// 插入（含分 P ref）
	want := LyricsMapping{
		SourceTrackRef:    "bili:BV1xx?p=2",
		SourceTitle:       "【4K】周杰伦 - 晴天",
		SourceArtist:      "搬运号",
		Mode:              LyricsModeAuto,
		MatchedTrackRef:   "ncm:186016",
		MatchedProvider:   "ncm",
		MatchedTitle:      "晴天",
		MatchedArtist:     "周杰伦",
		MatchedDurationMs: 269000,
		LRC:               "[00:00.00]故事的小黄花",
		TLRC:              "[00:00.00]Little yellow flower",
		OffsetMs:          1500,
		UpdatedBy:         "system",
		UpdatedAt:         1700000001000,
		ExpiresAt:         0,
	}
	if err := st.UpsertLyricsMapping(ctx, want); err != nil {
		t.Fatalf("UpsertLyricsMapping: %v", err)
	}
	got, err := st.GetLyricsMapping(ctx, want.SourceTrackRef)
	if err != nil {
		t.Fatalf("GetLyricsMapping: %v", err)
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// 覆盖更新
	want.Mode = LyricsModeManual
	want.MatchedTrackRef = "qq:0039MnYb0qxYhV"
	want.MatchedProvider = "qq"
	want.TLRC = ""
	want.UpdatedBy = "admin-1"
	want.UpdatedAt = 1700000002000
	if err := st.UpsertLyricsMapping(ctx, want); err != nil {
		t.Fatalf("UpsertLyricsMapping overwrite: %v", err)
	}
	got, err = st.GetLyricsMapping(ctx, want.SourceTrackRef)
	if err != nil {
		t.Fatalf("GetLyricsMapping after overwrite: %v", err)
	}
	if got != want {
		t.Fatalf("after overwrite got %+v, want %+v", got, want)
	}

	// 删除与幂等删除
	if err := st.DeleteLyricsMapping(ctx, want.SourceTrackRef); err != nil {
		t.Fatalf("DeleteLyricsMapping: %v", err)
	}
	if _, err := st.GetLyricsMapping(ctx, want.SourceTrackRef); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("after delete got err=%v, want sql.ErrNoRows", err)
	}
	if err := st.DeleteLyricsMapping(ctx, want.SourceTrackRef); err != nil {
		t.Fatalf("idempotent DeleteLyricsMapping failed: %v", err)
	}
}

func TestUpdateLyricsOffsetModes(t *testing.T) {
	st := openTestLyricsStore(t)
	ctx := context.Background()

	cases := []struct {
		ref     string
		mode    string
		wantOK  bool
	}{
		{"bili:auto", LyricsModeAuto, true},
		{"bili:manual", LyricsModeManual, true},
		{"bili:custom", LyricsModeCustom, true},
		{"bili:none", LyricsModeNone, false},
		{"bili:miss", LyricsModeMiss, false},
	}

	for _, tc := range cases {
		if err := st.UpsertLyricsMapping(ctx, LyricsMapping{
			SourceTrackRef: tc.ref,
			Mode:           tc.mode,
			LRC:            "[00:01.00]line",
			UpdatedAt:      1000,
		}); err != nil {
			t.Fatalf("seed %s: %v", tc.ref, err)
		}
		err := st.UpdateLyricsOffset(ctx, tc.ref, -2500, "editor-1", 2000)
		if tc.wantOK {
			if err != nil {
				t.Fatalf("UpdateLyricsOffset(%s): unexpected err %v", tc.mode, err)
			}
			got, err := st.GetLyricsMapping(ctx, tc.ref)
			if err != nil {
				t.Fatal(err)
			}
			if got.OffsetMs != -2500 || got.UpdatedBy != "editor-1" || got.UpdatedAt != 2000 {
				t.Fatalf("mode %s updated row = %+v", tc.mode, got)
			}
		} else {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("UpdateLyricsOffset(%s) = %v, want sql.ErrNoRows", tc.mode, err)
			}
		}
	}

	if err := st.UpdateLyricsOffset(ctx, "bili:missing", 500, "editor", 3000); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("UpdateLyricsOffset missing = %v, want sql.ErrNoRows", err)
	}
}

func TestListLyricsMappingsFilterAndPagination(t *testing.T) {
	st := openTestLyricsStore(t)
	ctx := context.Background()

	seed := []LyricsMapping{
		{
			SourceTrackRef:  "bili:BV1_100%",
			SourceTitle:     "YOASOBI - Idol",
			SourceArtist:    "UP_Alpha",
			Mode:            LyricsModeAuto,
			MatchedTrackRef: "ncm:101",
			MatchedProvider: "ncm",
			MatchedTitle:    "アイドル",
			MatchedArtist:   "YOASOBI",
			LRC:             "[00:01.00]lrc1",
			TLRC:            "[00:01.00]tlrc1",
			UpdatedAt:       1000,
		},
		{
			SourceTrackRef:  "bili:BV2",
			SourceTitle:     "陈奕迅《孤勇者》",
			SourceArtist:    "音乐合集",
			Mode:            LyricsModeManual,
			MatchedTrackRef: "qq:mid_202",
			MatchedProvider: "qq",
			MatchedTitle:    "孤勇者",
			MatchedArtist:   "Eason Chan",
			LRC:             "[00:01.00]lrc2",
			TLRC:            "",
			UpdatedAt:       3000,
		},
		{
			SourceTrackRef: "local:uuid-3",
			SourceTitle:    "Custom Demo",
			SourceArtist:   "Indie Band",
			Mode:           LyricsModeCustom,
			LRC:            "[00:01.00]lrc3",
			TLRC:           "[00:01.00]tlrc3",
			UpdatedAt:      2000,
		},
		{
			SourceTrackRef: "bili:BV4",
			SourceTitle:    "鬼畜素材",
			SourceArtist:   "某UP",
			Mode:           LyricsModeMiss,
			UpdatedAt:      4000,
			ExpiresAt:      9000,
		},
	}
	for _, m := range seed {
		if err := st.UpsertLyricsMapping(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	// 默认按 updated_at DESC 排序，并校验 HasTLRC
	items, total, err := st.ListLyricsMappings(ctx, LyricsMappingFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(items) != 4 {
		t.Fatalf("total=%d len=%d, want 4", total, len(items))
	}
	wantOrder := []string{"bili:BV4", "bili:BV2", "local:uuid-3", "bili:BV1_100%"}
	for i, wantRef := range wantOrder {
		if items[i].SourceTrackRef != wantRef {
			t.Fatalf("order[%d] = %q, want %q", i, items[i].SourceTrackRef, wantRef)
		}
	}
	if items[1].HasTLRC {
		t.Fatal("BV2 should have HasTLRC=false")
	}
	if !items[2].HasTLRC || !items[3].HasTLRC {
		t.Fatal("uuid-3 and BV1_100% should have HasTLRC=true")
	}

	// 分页
	page, total, err := st.ListLyricsMappings(ctx, LyricsMappingFilter{Limit: 2, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(page) != 2 || page[0].SourceTrackRef != "bili:BV2" || page[1].SourceTrackRef != "local:uuid-3" {
		t.Fatalf("pagination mismatch: total=%d page=%+v", total, page)
	}

	// 按 mode 精确过滤
	manualItems, total, err := st.ListLyricsMappings(ctx, LyricsMappingFilter{Mode: LyricsModeManual})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(manualItems) != 1 || manualItems[0].SourceTrackRef != "bili:BV2" {
		t.Fatalf("mode filter mismatch: total=%d items=%+v", total, manualItems)
	}

	// 大小写不敏感匹配 matched_artist
	easonItems, total, err := st.ListLyricsMappings(ctx, LyricsMappingFilter{Query: "eAsOn"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(easonItems) != 1 || easonItems[0].SourceTrackRef != "bili:BV2" {
		t.Fatalf("case-insensitive query mismatch: total=%d items=%+v", total, easonItems)
	}

	// LIKE 通配符 % 和 _ 正确转义，只命中字面包含 "100%" 的条目
	escapedItems, total, err := st.ListLyricsMappings(ctx, LyricsMappingFilter{Query: "100%"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(escapedItems) != 1 || escapedItems[0].SourceTrackRef != "bili:BV1_100%" {
		t.Fatalf("wildcard escape mismatch: total=%d items=%+v", total, escapedItems)
	}

	// 匹配 matched_track_ref
	refItems, total, err := st.ListLyricsMappings(ctx, LyricsMappingFilter{Query: "ncm:101"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || refItems[0].SourceTrackRef != "bili:BV1_100%" {
		t.Fatalf("matched_track_ref query mismatch: total=%d items=%+v", total, refItems)
	}
}
