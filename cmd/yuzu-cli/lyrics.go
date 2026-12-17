// lyrics.go — 歌词查询、跨平台候选搜索、人工绑定、自定义导入、偏移调整与映射列表命令。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/client"
)

func isFlagSet(name string) bool {
	found := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func cmdLyricsGet(ctx context.Context, trackRef string) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsGet(ctx, *server, token, trackRef, *lyricsRaw, os.Stdout)
}

func runLyricsGet(ctx context.Context, serverURL, token, trackRef string, raw bool, out io.Writer) error {
	res, err := client.RESTGetLyrics(ctx, serverURL, token, trackRef)
	if err != nil {
		return err
	}
	if raw {
		if res.Type == "none" || strings.TrimSpace(res.LRC) == "" {
			fmt.Fprintln(out, "(no lyrics)")
			return nil
		}
		fmt.Fprint(out, res.LRC)
		if !strings.HasSuffix(res.LRC, "\n") {
			fmt.Fprintln(out)
		}
		return nil
	}
	writeLyricsSummary(out, trackRef, res)
	return nil
}

func cmdLyricsSearch(ctx context.Context, query string) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	prov := "all"
	if isFlagSet("provider") {
		prov = *provider
	}
	lim := 15
	if isFlagSet("limit") {
		lim = *limit
	}
	return runLyricsSearch(ctx, *server, token, query, prov, lim, os.Stdout)
}

func runLyricsSearch(ctx context.Context, serverURL, token, query, prov string, lim int, out io.Writer) error {
	resp, err := client.RESTSearchLyrics(ctx, serverURL, token, query, "", prov, lim)
	if err != nil {
		return err
	}
	if len(resp.Candidates) == 0 {
		fmt.Fprintln(out, "(no candidates)")
		return nil
	}
	for i, c := range resp.Candidates {
		fmt.Fprintf(out, "%2d. [%-4s] %-22s %-30s %-20s %s\n",
			i+1, c.Provider, c.TrackRef, c.Title, c.Artist, formatLyricsDuration(c.DurationMs))
	}
	return nil
}

func cmdLyricsBind(ctx context.Context, trackRef, matchedTrackRef string) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsBind(ctx, *server, token, trackRef, matchedTrackRef, *lyricsOffsetMs, os.Stdout)
}

func runLyricsBind(ctx context.Context, serverURL, token, trackRef, matchedTrackRef string, offsetMs int64, out io.Writer) error {
	res, err := client.RESTBindLyrics(ctx, serverURL, token, trackRef, matchedTrackRef, offsetMs)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "bound: %s -> %s (source=%s, offset_ms=%d, lines=%d, has_tlrc=%v)\n",
		trackRef,
		orNone(res.Meta.MatchedTrackRef),
		res.Meta.Source,
		res.Meta.OffsetMs,
		countLRCLines(res.LRC),
		strings.TrimSpace(res.TLRC) != "",
	)
	return nil
}

func cmdLyricsCustom(ctx context.Context, trackRef, lrcPath string) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsCustom(ctx, *server, token, trackRef, lrcPath, *lyricsTLRCFile, *lyricsOffsetMs, os.Stdout)
}

func runLyricsCustom(ctx context.Context, serverURL, token, trackRef, lrcPath, tlrcPath string, offsetMs int64, out io.Writer) error {
	lrcBytes, err := os.ReadFile(lrcPath)
	if err != nil {
		return fmt.Errorf("read lrc file %q: %w", lrcPath, err)
	}
	lrcText := stripUTF8BOM(string(lrcBytes))
	var tlrcText string
	if tlrcPath != "" {
		tlrcBytes, err := os.ReadFile(tlrcPath)
		if err != nil {
			return fmt.Errorf("read tlrc file %q: %w", tlrcPath, err)
		}
		tlrcText = stripUTF8BOM(string(tlrcBytes))
	}
	res, err := client.RESTSetCustomLyrics(ctx, serverURL, token, trackRef, lrcText, tlrcText, offsetMs)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "custom lyrics saved: %s (source=%s, offset_ms=%d, lines=%d, has_tlrc=%v)\n",
		trackRef,
		res.Meta.Source,
		res.Meta.OffsetMs,
		countLRCLines(res.LRC),
		strings.TrimSpace(res.TLRC) != "",
	)
	return nil
}

func cmdLyricsOffset(ctx context.Context, trackRef string, offsetMs int64) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsOffset(ctx, *server, token, trackRef, offsetMs, os.Stdout)
}

func runLyricsOffset(ctx context.Context, serverURL, token, trackRef string, offsetMs int64, out io.Writer) error {
	res, err := client.RESTSetLyricsOffset(ctx, serverURL, token, trackRef, offsetMs)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "offset updated: %s (source=%s, offset_ms=%d)\n",
		trackRef, res.Meta.Source, res.Meta.OffsetMs)
	return nil
}

func cmdLyricsNone(ctx context.Context, trackRef string) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsNone(ctx, *server, token, trackRef, os.Stdout)
}

func runLyricsNone(ctx context.Context, serverURL, token, trackRef string, out io.Writer) error {
	res, err := client.RESTMarkNoLyrics(ctx, serverURL, token, trackRef)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "marked no lyrics: %s (source=%s)\n", trackRef, res.Meta.Source)
	return nil
}

func cmdLyricsReset(ctx context.Context, trackRef string) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsReset(ctx, *server, token, trackRef, *lyricsRematch, os.Stdout)
}

func runLyricsReset(ctx context.Context, serverURL, token, trackRef string, rematch bool, out io.Writer) error {
	res, err := client.RESTResetLyrics(ctx, serverURL, token, trackRef, rematch)
	if err != nil {
		return err
	}
	if !rematch || res == nil {
		fmt.Fprintf(out, "reset: %s\n", trackRef)
		return nil
	}
	fmt.Fprintf(out, "reset & rematched: %s\n", trackRef)
	writeLyricsSummary(out, trackRef, *res)
	return nil
}

func cmdLyricsList(ctx context.Context) error {
	token, err := restToken(ctx)
	if err != nil {
		return err
	}
	return runLyricsList(ctx, *server, token, *lyricsQuery, *lyricsMode, *limit, *lyricsOffset, os.Stdout)
}

func runLyricsList(ctx context.Context, serverURL, token, query, mode string, lim, offset int, out io.Writer) error {
	resp, err := client.RESTListLyricsMappings(ctx, serverURL, token, query, mode, lim, offset)
	if err != nil {
		return err
	}
	if len(resp.Mappings) == 0 {
		fmt.Fprintf(out, "(no mappings) total=%d\n", resp.Total)
		return nil
	}
	fmt.Fprintf(out, "total: %d  showing: %d (limit=%d, offset=%d)\n",
		resp.Total, len(resp.Mappings), resp.Limit, resp.Offset)
	for _, m := range resp.Mappings {
		matched := m.MatchedTrackRef
		if matched == "" {
			matched = "-"
		}
		tlrcFlag := "no"
		if m.HasTLRC {
			tlrcFlag = "yes"
		}
		updated := "-"
		if m.UpdatedAt > 0 {
			updated = time.UnixMilli(m.UpdatedAt).Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(out, "%-22s %-6s %-22s offset=%-6d tlrc=%-3s %s  %s — %s\n",
			m.SourceTrackRef, m.Mode, matched, m.OffsetMs, tlrcFlag, updated, m.SourceTitle, m.SourceArtist)
	}
	return nil
}

func writeLyricsSummary(out io.Writer, trackRef string, res client.LyricsResponse) {
	fmt.Fprintf(out, "track_ref: %s\n", trackRef)
	fmt.Fprintf(out, "type:      %s\n", res.Type)
	fmt.Fprintf(out, "source:    %s (editable=%v)\n", res.Meta.Source, res.Meta.Editable)
	if res.Meta.MatchedTrackRef != "" {
		matched := res.Meta.MatchedTrackRef
		if res.Meta.MatchedProvider != "" {
			matched += " [" + res.Meta.MatchedProvider + "]"
		}
		if res.Meta.MatchedTitle != "" || res.Meta.MatchedArtist != "" {
			matched += fmt.Sprintf("  %s — %s", res.Meta.MatchedTitle, res.Meta.MatchedArtist)
		}
		if res.Meta.MatchedDurationMs > 0 {
			matched += " (" + formatLyricsDuration(res.Meta.MatchedDurationMs) + ")"
		}
		fmt.Fprintf(out, "matched:   %s\n", matched)
	}
	fmt.Fprintf(out, "offset_ms: %d\n", res.Meta.OffsetMs)
	fmt.Fprintf(out, "lines:     %d  has_tlrc: %v\n", countLRCLines(res.LRC), strings.TrimSpace(res.TLRC) != "")
	if res.Meta.SuggestedQuery != "" {
		fmt.Fprintf(out, "suggested: %s\n", res.Meta.SuggestedQuery)
	}
	if res.Meta.UpdatedAt > 0 {
		ts := time.UnixMilli(res.Meta.UpdatedAt).Local().Format(time.RFC3339)
		if res.Meta.UpdatedBy != "" {
			fmt.Fprintf(out, "updated:   %s by %s\n", ts, res.Meta.UpdatedBy)
		} else {
			fmt.Fprintf(out, "updated:   %s\n", ts)
		}
	}
}

func countLRCLines(lrc string) int {
	if strings.TrimSpace(lrc) == "" {
		return 0
	}
	n := 0
	for _, line := range strings.Split(lrc, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func formatLyricsDuration(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	totalSec := ms / 1000
	return fmt.Sprintf("%d:%02d", totalSec/60, totalSec%60)
}

func stripUTF8BOM(s string) string {
	return strings.TrimPrefix(s, "\xef\xbb\xbf")
}
