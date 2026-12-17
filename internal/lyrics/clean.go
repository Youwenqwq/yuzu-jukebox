package lyrics

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
)

var (
	// bracketPairRe 匹配常见成对括号及其内容（非嵌套单层）。
	bracketPairRe = regexp.MustCompile(`【([^】]*)】|\[([^\]]*)\]|\(([^)]*)\)|（([^）]*)）|〖([^〗]*)〗|〔([^〕]*)〕`)

	// bookQuoteRe 匹配书名号/日文引号。
	bookQuoteRe = regexp.MustCompile(`《([^》]+)》|『([^』]+)』|「([^」]+)」`)

	// trackIndexPrefixRe 去除分 P / 合集序号前缀：
	// 如 "01. " / "03-" / "P1 " / "Part 2 " / "【1】" / "[02]" / "1、"
	// 不误伤 4 位年份或独立数字歌名（如 "1973"、"2002"、"7 Years"）。
	trackIndexPrefixRe = regexp.MustCompile(`(?i)^(?:(?:p|part|ep)\s*\d{1,3}(?:\s*[.\-、_:：)\]]\s*|\s+)|【\s*\d{1,3}\s*】\s*|\[\s*\d{1,3}\s*\]\s*|\d{1,2}\s*[.\-、_:：)\]]\s*)`)

	// purePartTitleRe 判定纯分 P 编号（无歌名信息，需回退到 Album）。
	purePartTitleRe = regexp.MustCompile(`(?i)^(?:(?:p|part|ep|disc|cd)\s*\d{1,3}|\d{1,3})$`)

	// qualityTokenRe 识别粘连在一起的分辨率/帧率/音频规格词（如 4K60FPS、1080P60帧、Hi-Res）。
	qualityTokenRe = regexp.MustCompile(`(?i)(?:^|\b)(?:\d{3,4}p(?:\d{2,3}(?:fps|帧))?|[248]k(?:\d{2,3}(?:fps|帧))?|\d{2,3}fps|\d{2,3}帧|\d{3,4}kbps|hi-?res|hdr\d*|flac|alac|ape|wav|dsd|aac|mp3|dolby(?:\s+atmos)?)(?:\b|$)`)

	// standaloneNoiseRe 移除散落在括号外的常见 B 站尾缀/前缀噪声词组。
	standaloneNoiseRe = regexp.MustCompile(`(?i)(?:` +
		`official\s+music\s+video|official\s+video|official\s+audio|official\s+mv|music\s+video|` +
		`4k\s*60\s*(?:fps|帧)|8k\s*60\s*(?:fps|帧)|1080p\s*60\s*(?:fps|帧)|` +
		`ai\s*修复|4k\s*修复|高清修复|杜比全景声|空间音频|全景声|` +
		`中日双语字幕|中英双语字幕|双语字幕|中日双语|中英双语|中文字幕|动态歌词|滚动歌词|附歌词|带歌词|含歌词|` +
		`官方\s*mv|官方现场|官方版|纯享版|纯享|完整版|无损音质|高音质|高清版|纯音频|无损|高清|超清|蓝光|熟肉|生肉|修复|` +
		`live\s*现场|现场版|演唱会现场|音乐节现场|官方|` +
		`(?:\b(?:4k|8k|2k|1080p|720p|60fps|120fps|hi-?res|flac|mv|pv|amv|mad|lyrics?|hq|sq)\b)` +
		`)`)

	// explicitSepRe 显式歌手-歌名分隔符（保留 A-Lin / Hi-Res / Lo-Fi 中的紧贴 ASCII 连字符）。
	explicitSepRe = regexp.MustCompile(`\s+(?:-|—|–|―|\|)\s+|\s*(?:—|–|―|｜)\s*`)

	multiSpaceRe = regexp.MustCompile(`\s+`)
)

// asciiNoiseWords 仅在完整词边界匹配的英文噪声词（避免 "ed" 误伤 "Red"、"live" 误伤 "Alive"）。
var asciiNoiseWords = map[string]struct{}{
	"4k": {}, "8k": {}, "2k": {}, "1080p": {}, "720p": {}, "60fps": {}, "120fps": {}, "30fps": {},
	"hdr": {}, "hd": {}, "uhd": {}, "hires": {}, "hi": {}, "res": {}, "flac": {}, "ape": {},
	"wav": {}, "alac": {}, "dsd": {}, "sq": {}, "hq": {}, "320k": {}, "dolby": {}, "atmos": {},
	"official": {}, "music": {}, "video": {}, "audio": {}, "mv": {}, "pv": {}, "amv": {}, "mad": {},
	"full": {}, "ver": {}, "version": {}, "lyrics": {}, "lyric": {}, "lrc": {}, "sub": {}, "subs": {},
	"cc": {}, "live": {}, "cover": {}, "remaster": {}, "remastered": {}, "bgm": {}, "ost": {},
	"op": {}, "ed": {}, "ins": {}, "inst": {}, "instrumental": {}, "karaoke": {}, "offvocal": {},
	"vocal": {}, "acoustic": {}, "unplugged": {}, "remix": {}, "dj": {}, "ai": {}, "fps": {},
}

// cjkNoiseSubstrings 在括号内出现的中文/日文噪声关键词。
var cjkNoiseSubstrings = []string{
	"无损", "無損", "高音质", "高音質", "音质", "音質", "超清", "高清", "蓝光", "藍光",
	"杜比", "全景声", "全景聲", "空间音频", "修复", "修復", "重制", "重製",
	"官方", "纯享", "純享", "完整版", "完整", "动态歌词", "動態歌詞", "滚动歌词",
	"附歌词", "附歌詞", "带歌词", "含歌词", "歌词", "歌詞",
	"中日双语", "中日雙語", "中英双语", "中英雙語", "双语字幕", "雙語字幕", "中文字幕",
	"中字", "双语", "雙語", "字幕", "熟肉", "生肉", "翻译", "翻譯", "罗马音", "羅馬音",
	"现场", "現場", "演唱会", "演唱會", "音乐节", "音樂節",
	"纯音频", "純音頻", "音频", "音頻", "伴奏", "消音", "原版", "原唱", "原曲",
	"翻唱", "二创", "二創", "鬼畜", "剪辑", "剪輯", "混剪", "踩点", "踩點",
	"女声版", "男声版", "女生版", "男生版", "合唱版", "独唱", "吉他版", "钢琴版",
	"精选", "精選", "珍藏", "合集", "歌单", "歌單", "单曲循环", "循环",
	"主题曲", "主題曲", "片头曲", "片尾曲", "插曲", "推广曲", "宣传曲",
	"新歌", "首发", "首發", "试听", "試聽", "推荐", "推薦", "必听", "神曲", "音乐", "音樂",
	"国语", "粤语", "粵語", "华语", "華語", "日文", "英文", "韩语", "韓語", "中日", "中英",
}

// CleanQuery 清洗来源曲目的标题与元数据，构造适合跨平台检索的 Query、Title、Artist
// 以及降级检索用的 ExtraQueries。
func CleanQuery(track provider.Track) ParsedQuery {
	rawTitle := strings.TrimSpace(track.Title)
	pid, _, _ := track.Ref.Split()
	isTrustedArtist := pid != "bili" && pid != ""

	// 1. 先处理分 P / 曲目编号前缀。
	workingTitle := stripTrackPrefix(rawTitle)
	usedAlbumFallback := false
	if (workingTitle == "" || purePartTitleRe.MatchString(workingTitle)) && strings.TrimSpace(track.Album) != "" {
		workingTitle = strings.TrimSpace(track.Album)
		usedAlbumFallback = true
	}

	// 2. 清洗标题本身，提取候选 Title / Artist / 括号别名。
	title, artist, aliases, ambiguous := parseTitleText(workingTitle)

	// 3. 若是多 P 视频（Album 为视频总标题）且分 P 标题未抽出歌手，尝试从 Album 抽取歌手线索。
	if !usedAlbumFallback && artist == "" && pid == "bili" && strings.TrimSpace(track.Album) != "" {
		if albumArtist := extractArtistFromAlbum(track.Album); albumArtist != "" {
			artist = albumArtist
		}
	}

	// 4. 对于 local 等结构化来源，若标题内未解析出歌手，采用 track.Artist。
	if artist == "" && isTrustedArtist {
		artist = cleanArtistText(track.Artist)
	}

	// 如果 title 被洗空，回退到去括号后的原文或 rawTitle。
	if title == "" {
		title = collapseSpaces(trimNoiseText(workingTitle))
		if title == "" {
			title = rawTitle
		}
	}

	// 5. 构造主查询词与降级备用查询词。
	query := buildCombinedQuery(title, artist)
	extra := make([]string, 0, 3)
	addExtra := func(q string) {
		q = collapseSpaces(q)
		if q == "" || strings.EqualFold(q, query) {
			return
		}
		for _, existing := range extra {
			if strings.EqualFold(existing, q) {
				return
			}
		}
		extra = append(extra, q)
	}

	// 若主查询含歌手，降级提供纯歌名（防误抽出噪声/UP主名导致搜索无结果）。
	if artist != "" {
		addExtra(title)
	}
	// 若标题含有括注副标题（如 "スパークル (movie ver.)"），降级提供去括注纯歌名。
	if stripped := stripAllBrackets(title); stripped != "" && stripped != title {
		addExtra(buildCombinedQuery(stripped, artist))
		addExtra(stripped)
	}
	// 若括号里保留了英文/日文别名（如 YOASOBI「アイドル」(Idol)），追加别名检索词。
	for _, alias := range aliases {
		addExtra(buildCombinedQuery(alias, artist))
	}

	return ParsedQuery{
		Query:          query,
		Title:          title,
		Artist:         artist,
		RawTitle:       rawTitle,
		ExtraQueries:   extra,
		ambiguousOrder: ambiguous,
	}
}

// SuggestedQuery 返回适合前端搜索框预填的稳定检索词。
func SuggestedQuery(track provider.Track) string {
	pq := CleanQuery(track)
	if pq.Query != "" {
		return pq.Query
	}
	return strings.TrimSpace(track.Title)
}

func stripTrackPrefix(s string) string {
	s = strings.TrimSpace(s)
	if purePartTitleRe.MatchString(s) {
		return s
	}
	for range 2 {
		next := trackIndexPrefixRe.ReplaceAllString(s, "")
		next = strings.TrimSpace(next)
		if next == s || next == "" {
			break
		}
		s = next
	}
	return s
}

func parseTitleText(raw string) (title, artist string, aliases []string, ambiguous bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", nil, false
	}

	// 第一步：剥离噪声括号（保留有意义的副标题/别名括号）。
	s = stripNoiseBrackets(s)

	// 第二步：检查书名号 《...》 / 『...』 / 「...」。
	if loc := findMeaningfulBookQuote(s); loc != nil {
		quotedTitle := cleanTitleEdge(loc.inner)
		before := s[:loc.start]
		after := s[loc.end:]

		// 从书名号后半段提取有意义的括号别名（例如 "(Idol)"），然后清洗前后文本。
		afterAliases, afterNoParens := extractMeaningfulParens(after)
		aliases = append(aliases, afterAliases...)

		beforeClean := cleanCandidateSide(before)
		afterClean := cleanCandidateSide(afterNoParens)

		// 优先取书名号前的干净人名；若为空再看书名号后（如 "《起风了》- 买辣椒也用券"）。
		if looksLikeArtist(beforeClean) {
			artist = beforeClean
		} else if looksLikeArtist(afterClean) {
			artist = afterClean
		}
		return quotedTitle, artist, aliases, false
	}

	// 第三步：清洗游离噪声标签。
	s = trimNoiseText(s)

	// 第四步：按分隔符拆分为左右两段（优先显式分隔符，其次 CJK 紧贴连字符）。
	if left, right, ok := splitArtistTitle(s); ok {
		left = cleanCandidateSide(left)
		right = cleanCandidateSide(right)
		if left != "" && right != "" {
			// 默认 "歌手 - 歌名"，但标记 ambiguous=true，打分时兼容 "歌名 - 歌手"。
			return right, left, aliases, true
		}
		if right != "" {
			return right, "", aliases, false
		}
		if left != "" {
			return left, "", aliases, false
		}
	}

	return cleanTitleEdge(s), "", aliases, false
}

type quoteMatch struct {
	start int
	end   int
	inner string
}

func findMeaningfulBookQuote(s string) *quoteMatch {
	indices := bookQuoteRe.FindAllStringSubmatchIndex(s, -1)
	for _, idx := range indices {
		var inner string
		for g := 2; g+1 < len(idx); g += 2 {
			if idx[g] >= 0 && idx[g+1] >= 0 {
				inner = strings.TrimSpace(s[idx[g]:idx[g+1]])
				break
			}
		}
		if inner == "" || isNoiseBracketContent(inner) {
			continue
		}
		return &quoteMatch{start: idx[0], end: idx[1], inner: inner}
	}
	return nil
}

func stripNoiseBrackets(s string) string {
	return bracketPairRe.ReplaceAllStringFunc(s, func(match string) string {
		inner := extractBracketInner(match)
		if strings.TrimSpace(inner) == "" || isNoiseBracketContent(inner) {
			return " "
		}
		return match
	})
}

func stripAllBrackets(s string) string {
	return collapseSpaces(bracketPairRe.ReplaceAllString(s, " "))
}

func extractMeaningfulParens(s string) (aliases []string, remainder string) {
	rem := bracketPairRe.ReplaceAllStringFunc(s, func(match string) string {
		inner := strings.TrimSpace(extractBracketInner(match))
		if inner == "" || isNoiseBracketContent(inner) {
			return " "
		}
		cleaned := cleanTitleEdge(trimNoiseText(inner))
		if cleaned != "" && len([]rune(cleaned)) <= 40 {
			aliases = append(aliases, cleaned)
		}
		return " "
	})
	return aliases, rem
}

func extractBracketInner(match string) string {
	runes := []rune(match)
	if len(runes) < 2 {
		return ""
	}
	return string(runes[1 : len(runes)-1])
}

// isNoiseBracketContent 判断括号内文本是否属于技术参数/搬运标签/版本噪声。
func isNoiseBracketContent(inner string) bool {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return true
	}
	// 纯数字或分 P 标记如 [01] / (1)
	if purePartTitleRe.MatchString(trimmed) {
		return true
	}

	// 将括号内容按常见分隔符拆成若干子片段逐一判定；
	// 只要全部子片段均为噪声，或者包含强技术参数词且剩余无实质内容，就视为噪声括号。
	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		switch r {
		case '/', '|', '｜', '·', '•', ',', '，', '、', '+', '&', '-', '_', ':', '：', ' ':
			return true
		default:
			return unicode.IsSpace(r)
		}
	})
	if len(parts) == 0 {
		return true
	}

	noiseParts := 0
	for _, part := range parts {
		if isNoiseToken(part) {
			noiseParts++
		}
	}
	return noiseParts == len(parts)
}

func isNoiseToken(tok string) bool {
	t := strings.TrimSpace(tok)
	if t == "" {
		return true
	}
	low := strings.ToLower(t)
	if _, ok := asciiNoiseWords[low]; ok {
		return true
	}
	if qualityTokenRe.MatchString(low) {
		// 去掉所有质量参数后再看是否还有实质内容
		rest := strings.TrimSpace(qualityTokenRe.ReplaceAllString(low, ""))
		if rest == "" {
			return true
		}
		low = rest
	}
	for _, kw := range cjkNoiseSubstrings {
		if strings.Contains(low, kw) {
			// 把命中的中文噪声词与常见助词剥掉，若无剩余则整词为噪声
			rest := low
			for _, sub := range cjkNoiseSubstrings {
				rest = strings.ReplaceAll(rest, sub, "")
			}
			rest = qualityTokenRe.ReplaceAllString(rest, "")
			rest = strings.Trim(rest, " 版式级的之与和及./·•-+()（）[]【】")
			if rest == "" {
				return true
			}
			// 针对纯中文噪声组合词（如 "Hi-Res无损音质"、"4K60FPS纯享"）进一步检查剩余英文词
			allASCII := true
			for _, w := range strings.Fields(rest) {
				if _, ok := asciiNoiseWords[w]; !ok {
					allASCII = false
					break
				}
			}
			if allASCII {
				return true
			}
		}
	}
	return false
}

func trimNoiseText(s string) string {
	s = standaloneNoiseRe.ReplaceAllString(s, " ")
	return collapseSpaces(s)
}

func splitArtistTitle(s string) (left, right string, ok bool) {
	if loc := explicitSepRe.FindStringIndex(s); loc != nil {
		return s[:loc[0]], s[loc[1]:], true
	}
	// 兜底：若存在被 CJK 字符夹住的紧贴连字符（如 "周杰伦-晴天"），允许拆分；
	// 避免误拆 "A-Lin"、"G-DRAGON"、"Lo-Fi"。
	runes := []rune(s)
	for i := 1; i < len(runes)-1; i++ {
		if runes[i] == '-' && isCJK(runes[i-1]) && isCJK(runes[i+1]) {
			return string(runes[:i]), string(runes[i+1:]), true
		}
	}
	return "", "", false
}

func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func cleanCandidateSide(s string) string {
	s = stripNoiseBrackets(s)
	s = trimNoiseText(s)
	s = strings.Trim(s, " \t\r\n-—–―｜|/:：·•,，、!！?？~～")
	// 去除残留的“的”尾缀（如 "周杰伦的《晴天》" → "周杰伦"）
	s = strings.TrimSuffix(s, "的")
	return collapseSpaces(strings.TrimSpace(s))
}

func cleanTitleEdge(s string) string {
	s = strings.Trim(s, " \t\r\n-—–―｜|/:：·•,，、")
	return collapseSpaces(s)
}

func cleanArtistText(s string) string {
	s = stripNoiseBrackets(s)
	return cleanTitleEdge(s)
}

func looksLikeArtist(s string) bool {
	if s == "" {
		return false
	}
	n := len([]rune(s))
	if n == 0 || n > 30 {
		return false
	}
	if isNoiseBracketContent(s) {
		return false
	}
	return true
}

// extractArtistFromAlbum 从多 P 视频的总标题中提取干净的歌手线索（如 "周杰伦 - 范特西 [FLAC]" → "周杰伦"）。
func extractArtistFromAlbum(album string) string {
	s := stripNoiseBrackets(strings.TrimSpace(album))
	if loc := findMeaningfulBookQuote(s); loc != nil {
		before := cleanCandidateSide(s[:loc.start])
		if looksLikeArtist(before) {
			return before
		}
	}
	s = trimNoiseText(s)
	if left, _, ok := splitArtistTitle(s); ok {
		left = cleanCandidateSide(left)
		if looksLikeArtist(left) {
			return left
		}
	}
	return ""
}

func buildCombinedQuery(title, artist string) string {
	title = collapseSpaces(title)
	artist = collapseSpaces(artist)
	if title == "" {
		return artist
	}
	if artist == "" {
		return title
	}
	if strings.Contains(strings.ToLower(title), strings.ToLower(artist)) {
		return title
	}
	return title + " " + artist
}

func collapseSpaces(s string) string {
	return strings.TrimSpace(multiSpaceRe.ReplaceAllString(s, " "))
}
