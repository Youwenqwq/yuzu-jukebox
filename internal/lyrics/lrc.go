package lyrics

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	// lrcTimestampRe 匹配标准及常见变体 LRC 时间标签：
	// [mm:ss.xx] / [mm:ss.xxx] / [mm:ss:xx] / [mm:ss]
	lrcTimestampRe = regexp.MustCompile(`\[(\d{1,3}):(\d{2})(?:[.:](\d{1,3}))?\]`)

	// lrcOffsetTagRe 匹配独立或行内的 [offset:±X] 标签。
	lrcOffsetTagRe = regexp.MustCompile(`(?i)\[offset\s*:\s*([+-]?\d+)\s*\]`)

	// lrcMetaTagRe 匹配非时间戳元数据标签（如 [ti:...] [ar:...] [al:...] [by:...]）。
	lrcMetaTagRe = regexp.MustCompile(`^\s*\[[a-zA-Z]{1,10}:[^\]]*\]\s*$`)

	// lrcCreditPrefixRe 识别常见的制作人员行（作词/作曲/编曲/混音等），不视作有效演唱歌词。
	lrcCreditPrefixRe = regexp.MustCompile(`(?i)^\s*(?:作词|作詞|作曲|编曲|編曲|制作人|製作人|监制|監製|混音|录音|錄音|母带|母帶|和声|和聲|吉他|贝斯|鼓|弦乐|词|詞|曲|演唱|歌手|原唱|翻唱|统筹|統籌|出品|发行|發行|by|lyricist|composer|arranger|producer|mixed|mastered)\s*[:：]`)
)

// ValidateLRC 校验自定义 LRC 合法性：非空、体积不超过 MaxCustomLRCBytes、
// 且至少包含一个有效 LRC 时间标签。
func ValidateLRC(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%w: lrc must not be empty", ErrInvalidLyrics)
	}
	if len(raw) > MaxCustomLRCBytes {
		return fmt.Errorf("%w: lrc exceeds %d bytes", ErrInvalidLyrics, MaxCustomLRCBytes)
	}
	if !lrcTimestampRe.MatchString(raw) {
		return fmt.Errorf("%w: lrc must contain at least one valid timestamp", ErrInvalidLyrics)
	}
	return nil
}

// ValidateOptionalTLRC 校验可选翻译歌词：空串合法，非空时体积不得超过 MaxCustomLRCBytes。
func ValidateOptionalTLRC(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > MaxCustomLRCBytes {
		return fmt.Errorf("%w: tlrc exceeds %d bytes", ErrInvalidLyrics, MaxCustomLRCBytes)
	}
	return nil
}

// ValidateOffset 校验偏移量是否在合法区间 [MinOffsetMs, MaxOffsetMs]。
func ValidateOffset(offsetMs int64) error {
	if offsetMs < MinOffsetMs || offsetMs > MaxOffsetMs {
		return fmt.Errorf("%w: must be between %d and %d ms", ErrInvalidOffset, MinOffsetMs, MaxOffsetMs)
	}
	return nil
}

// ShiftLRC 对 LRC 文本中的所有时间标签施加时间偏移并吸收原有 [offset:X] 标签。
//
// 符号约定：
//   - offsetMs > 0 表示延后歌词（新时间戳 = 原时间戳 + offsetMs）
//   - offsetMs < 0 表示提前歌词（新时间戳 = max(0, 原时间戳 + offsetMs)）
//   - 标准 LRC 内置 [offset:X] 中正 X 表示提前即减去 X ms，先吸收并移除该标签，
//     避免下游客户端二次叠加。
//
// 当 offsetMs == 0 且原文不含 [offset:...] 标签时，零损耗原样返回。
func ShiftLRC(raw string, offsetMs int64) string {
	if raw == "" {
		return raw
	}
	hasOffsetTag := lrcOffsetTagRe.MatchString(raw)
	if offsetMs == 0 && !hasOffsetTag {
		return raw
	}

	lineSep := "\n"
	if strings.Contains(raw, "\r\n") {
		lineSep = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")

	// 第一遍：吸收所有 [offset:X] 标签。标准 LRC 中若有多个 offset，按后出现的生效。
	var embeddedOffset int64
	if hasOffsetTag {
		for _, line := range lines {
			matches := lrcOffsetTagRe.FindAllStringSubmatch(line, -1)
			for _, m := range matches {
				if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
					embeddedOffset = v
				}
			}
		}
	}

	// 标准 LRC 正 offset 表示提前（减去 embeddedOffset），外部 offsetMs 正值表示延后（加上 offsetMs）。
	deltaMs := offsetMs - embeddedOffset

	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if hasOffsetTag && lrcOffsetTagRe.MatchString(line) {
			stripped := strings.TrimSpace(lrcOffsetTagRe.ReplaceAllString(line, ""))
			if stripped == "" {
				// 纯 [offset:...] 元数据行直接移除，避免留下多余空行
				continue
			}
			line = lrcOffsetTagRe.ReplaceAllString(line, "")
		}

		if lrcTimestampRe.MatchString(line) {
			line = lrcTimestampRe.ReplaceAllStringFunc(line, func(tok string) string {
				ms, ok := parseTimestampMs(tok)
				if !ok {
					return tok
				}
				return formatTimestampMs(ms + deltaMs)
			})
		}
		out = append(out, line)
	}
	return strings.Join(out, lineSep)
}

func parseTimestampMs(tok string) (int64, bool) {
	m := lrcTimestampRe.FindStringSubmatch(tok)
	if len(m) < 3 {
		return 0, false
	}
	mins, err1 := strconv.ParseInt(m[1], 10, 64)
	secs, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	var fracMs int64
	if len(m) >= 4 && m[3] != "" {
		frac, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil {
			return 0, false
		}
		switch len(m[3]) {
		case 1:
			fracMs = frac * 100
		case 2:
			fracMs = frac * 10
		default:
			fracMs = frac
		}
	}
	return mins*60_000 + secs*1000 + fracMs, true
}

func formatTimestampMs(ms int64) string {
	if ms <= 0 {
		return "[00:00.00]"
	}
	// 四舍五入到百分之一秒，同时自动处理 995ms 进位到下一秒/下一分钟。
	totalCentis := (ms + 5) / 10
	centis := totalCentis % 100
	totalSecs := totalCentis / 100
	secs := totalSecs % 60
	mins := totalSecs / 60
	return fmt.Sprintf("[%02d:%02d.%02d]", mins, secs, centis)
}

// HasUsableLyrics 判断一段 LRC 是否包含可用的真实歌词文本，
// 用于自动匹配阶段跳过空歌词、无时间标签歌词与“纯音乐，请欣赏”占位歌词。
func HasUsableLyrics(raw string) bool {
	if ValidateLRC(raw) != nil {
		return false
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for _, line := range lines {
		if !lrcTimestampRe.MatchString(line) {
			continue
		}
		text := strings.TrimSpace(lrcTimestampRe.ReplaceAllString(line, ""))
		if text == "" {
			continue
		}
		if lrcMetaTagRe.MatchString(text) {
			continue
		}
		if isInstrumentalPlaceholder(text) {
			continue
		}
		if lrcCreditPrefixRe.MatchString(text) {
			continue
		}
		return true
	}
	return false
}

var instrumentalPlaceholders = []string{
	"纯音乐请欣赏",
	"纯音乐敬请欣赏",
	"纯音乐请您欣赏",
	"此歌曲为没有填词的纯音乐",
	"没有填词的纯音乐",
	"纯音乐",
	"暂无歌词",
	"该歌曲暂无歌词",
	"instrumental",
	"nolyrics",
}

func isInstrumentalPlaceholder(text string) bool {
	norm := normalizeCompactText(text)
	if norm == "" {
		return true
	}
	for _, p := range instrumentalPlaceholders {
		if norm == p || strings.Contains(norm, "没有填词的纯音乐") || strings.Contains(norm, "纯音乐请欣赏") || strings.Contains(norm, "纯音乐请您欣赏") {
			return true
		}
	}
	return false
}
