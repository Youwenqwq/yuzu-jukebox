package lyrics

import (
	"errors"
	"strings"
	"testing"
)

func TestShiftLRC(t *testing.T) {
	t.Run("zero_offset_without_tag_passthrough", func(t *testing.T) {
		raw := "[ti:晴天]\n[00:01.23]故事的小黄花\n[00:05.678]从出生那年就飘着"
		got := ShiftLRC(raw, 0)
		if got != raw {
			t.Fatalf("expected verbatim passthrough:\ngot:  %q\nwant: %q", got, raw)
		}
	})

	t.Run("positive_offset_delays_timestamps", func(t *testing.T) {
		raw := "[ti:Test]\n[00:01.00]Line 1\n[00:59.50]Line 2"
		got := ShiftLRC(raw, 1500)
		want := "[ti:Test]\n[00:02.50]Line 1\n[01:01.00]Line 2"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("negative_offset_advances_and_clamps_to_zero", func(t *testing.T) {
		raw := "[00:00.80]Early\n[00:03.50]Normal"
		got := ShiftLRC(raw, -2000)
		want := "[00:00.00]Early\n[00:01.50]Normal"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("multi_timestamp_line_and_variant_formats", func(t *testing.T) {
		raw := "[00:10.00][01:20.500][02:00:25][03:00]Chorus"
		got := ShiftLRC(raw, 500)
		want := "[00:10.50][01:21.00][02:00.75][03:00.50]Chorus"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("millisecond_rounding_carry_to_next_second", func(t *testing.T) {
		raw := "[00:59.995]Boundary"
		got := ShiftLRC(raw, 10)
		want := "[01:00.01]Boundary"
		if got != want {
			t.Fatalf("got: %q, want: %q", got, want)
		}
	})

	t.Run("absorb_positive_embedded_offset_and_remove_tag", func(t *testing.T) {
		// 标准 LRC [offset:+500] 表示提前 500ms（即 -500ms）；再叠加外部 offsetMs = +1200ms，
		// 净变化 = +1200 - 500 = +700ms，且原 [offset:+500] 行必须被移除避免客户端二次叠加。
		raw := "[ti:Demo]\n[offset:+500]\n[00:10.00]Hello\n[00:20.00]World"
		got := ShiftLRC(raw, 1200)
		want := "[ti:Demo]\n[00:10.70]Hello\n[00:20.70]World"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
		if strings.Contains(strings.ToLower(got), "[offset:") {
			t.Fatalf("expected [offset:] tag to be removed, got:\n%s", got)
		}
	})

	t.Run("absorb_negative_embedded_offset_even_when_user_offset_zero", func(t *testing.T) {
		// 标准 LRC [offset:-300] 表示延后 300ms（0 - (-300) = +300ms）
		raw := "[offset:-300]\r\n[00:05.00]Hi"
		got := ShiftLRC(raw, 0)
		want := "[00:05.30]Hi"
		if got != want {
			t.Fatalf("got: %q, want: %q", got, want)
		}
	})
}

func TestValidationAndUsableLyrics(t *testing.T) {
	if err := ValidateLRC(""); !errors.Is(err, ErrInvalidLyrics) {
		t.Fatalf("empty LRC should fail with ErrInvalidLyrics, got %v", err)
	}
	if err := ValidateLRC("纯文本没有时间戳"); !errors.Is(err, ErrInvalidLyrics) {
		t.Fatalf("LRC without timestamp should fail with ErrInvalidLyrics, got %v", err)
	}
	oversize := "[00:01.00]" + strings.Repeat("a", MaxCustomLRCBytes)
	if err := ValidateLRC(oversize); !errors.Is(err, ErrInvalidLyrics) {
		t.Fatalf("oversize LRC should fail with ErrInvalidLyrics, got %v", err)
	}
	if err := ValidateLRC("[00:01.00]有效歌词"); err != nil {
		t.Fatalf("valid LRC rejected: %v", err)
	}

	if err := ValidateOptionalTLRC(""); err != nil {
		t.Fatalf("empty TLRC should be allowed, got %v", err)
	}
	if err := ValidateOptionalTLRC(strings.Repeat("x", MaxCustomLRCBytes+1)); !errors.Is(err, ErrInvalidLyrics) {
		t.Fatalf("oversize TLRC should fail with ErrInvalidLyrics, got %v", err)
	}

	for _, valid := range []int64{MinOffsetMs, -1500, 0, 1500, MaxOffsetMs} {
		if err := ValidateOffset(valid); err != nil {
			t.Fatalf("offset %d should be valid, got %v", valid, err)
		}
	}
	for _, invalid := range []int64{MinOffsetMs - 1, MaxOffsetMs + 1} {
		if err := ValidateOffset(invalid); !errors.Is(err, ErrInvalidOffset) {
			t.Fatalf("offset %d should fail with ErrInvalidOffset, got %v", invalid, err)
		}
	}

	unusable := []string{
		"",
		"no timestamps",
		"[00:00.00]纯音乐，请欣赏",
		"[00:00.00]此歌曲为没有填词的纯音乐，请您欣赏",
		"[00:00.00]Instrumental",
		"[00:00.00]作词：方文山\n[00:01.00]作曲：周杰伦",
	}
	for _, raw := range unusable {
		if HasUsableLyrics(raw) {
			t.Errorf("HasUsableLyrics(%q) = true, want false", raw)
		}
	}
	if !HasUsableLyrics("[00:00.00]作词：周杰伦\n[00:28.00]故事的小黄花") {
		t.Errorf("HasUsableLyrics should return true when real lyric lines exist")
	}
}
