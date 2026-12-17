package lyrics

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
)

const (
	// autoMatchThreshold 自动匹配最低置信度阈值，低于该分数直接判为 miss。
	autoMatchThreshold = 0.72

	// tieBreakScoreBand 允许进入次级优选（TLRC / provider 优先级）的最高分差带宽。
	tieBreakScoreBand = 0.03

	// maxDurationDiffMs 双方时长均已知时，超过 30 秒直接拒收。
	maxDurationDiffMs int64 = 30_000

	// minTitleSimilarity 标题相似度底线，避免歌手+时长偶合误匹配到完全无关的歌。
	minTitleSimilarity = 0.45

	// maxVerifyCandidates 自动匹配阶段最多拉取歌词核验的候选数量。
	maxVerifyCandidates = 6

	// candidateSearchLimit 自动匹配阶段每个 provider 单次搜索的候选上限。
	candidateSearchLimit = 8
)

// scoredCandidate 保存打分后的候选曲目。
type scoredCandidate struct {
	track      provider.Track
	providerID string
	score      float64
	titleSim   float64
	artistSim  float64
	durScore   float64
}

// verifiedCandidate 保存已拉取并核验过可用歌词的候选曲目。
type verifiedCandidate struct {
	scoredCandidate
	lyrics  provider.Lyrics
	hasTLRC bool
}

// providerPriorityRank 返回歌词来源 provider 的优先级序号（越小越优先）：
// ncm(0) > qq(1) > 其他按 ID 字典序。
func providerPriorityRank(id string) int {
	switch id {
	case "ncm":
		return 0
	case "qq":
		return 1
	default:
		return 2
	}
}

func compareProviderPriority(a, b string) int {
	ra, rb := providerPriorityRank(a), providerPriorityRank(b)
	if ra != rb {
		if ra < rb {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

// scoreCandidate 按标题相似度、时长差与歌手相似度综合计算候选匹配分（[0, 1]）。
// 返回 accepted=false 表示触发硬门槛拒收（如时长差 > 30s 或标题过低）。
func scoreCandidate(source provider.Track, pq ParsedQuery, cand provider.Track) (score, titleSim, artistSim, durScore float64, accepted bool) {
	durScore, durOK := scoreDuration(source.DurationMs, cand.DurationMs)
	if !durOK {
		return 0, 0, 0, 0, false
	}

	pid, _, _ := source.Ref.Split()
	isBili := pid == "bili"

	score, titleSim, artistSim = evalOrientation(pq.Title, pq.Artist, source.Artist, isBili, durScore, cand)

	// 若标题拆分来自无书名号分隔符（如 "歌名 - 歌手" 与 "歌手 - 歌名"），尝试互换后再取高分。
	if pq.ambiguousOrder && pq.Title != "" && pq.Artist != "" {
		s2, t2, a2 := evalOrientation(pq.Artist, pq.Title, source.Artist, isBili, durScore, cand)
		// 轻微惩罚互换分支，确保分数完全相同时保留规范序。
		if s2-0.005 > score {
			score, titleSim, artistSim = s2-0.005, t2, a2
		}
	}

	if titleSim < minTitleSimilarity {
		return score, titleSim, artistSim, durScore, false
	}
	return score, titleSim, artistSim, durScore, score >= autoMatchThreshold
}

func evalOrientation(queryTitle, queryArtist, sourceArtist string, isBili bool, durScore float64, cand provider.Track) (score, titleSim, artistSim float64) {
	titleSim = titleSimilarity(queryTitle, cand.Title)
	if queryArtist != "" {
		artistSim = artistSimilarity(queryArtist, cand.Artist)
		score = 0.55*titleSim + 0.25*artistSim + 0.20*durScore
		return clamp01(score), titleSim, artistSim
	}

	// 未能从标题抽出歌手时（常见于 B 站单曲搬运，source.Artist 是 UP 主而非原唱）：
	// 不因 UP 主名与歌手不符扣分；若 UP 主恰为原唱则给予温和加分。
	score = 0.72*titleSim + 0.28*durScore
	if isBili && strings.TrimSpace(sourceArtist) != "" {
		upSim := artistSimilarity(sourceArtist, cand.Artist)
		artistSim = upSim
		if upSim >= 0.80 {
			score += 0.08 * upSim
		}
	}
	return clamp01(score), titleSim, artistSim
}

func scoreDuration(sourceMs, candMs int64) (float64, bool) {
	if sourceMs <= 0 || candMs <= 0 {
		// 任一方时长未知时按中性分处理
		return 0.72, true
	}
	diff := sourceMs - candMs
	if diff < 0 {
		diff = -diff
	}
	switch {
	case diff <= 3_000:
		return 1.00, true
	case diff <= 8_000:
		return 0.88, true
	case diff <= 15_000:
		return 0.68, true
	case diff <= maxDurationDiffMs:
		return 0.30, true
	default:
		return 0, false
	}
}

// selectBestVerified 从核验通过的候选中执行最终决策：
// 在最高分 0.03 带宽内，优先带翻译（TLRC），再按 provider 优先级（ncm > qq > 其他）、
// 分数与 TrackRef 字典序稳定决胜。
func selectBestVerified(items []verifiedCandidate) (verifiedCandidate, bool) {
	if len(items) == 0 {
		return verifiedCandidate{}, false
	}

	bestScore := items[0].score
	for _, it := range items[1:] {
		if it.score > bestScore {
			bestScore = it.score
		}
	}

	band := make([]verifiedCandidate, 0, len(items))
	for _, it := range items {
		if it.score >= bestScore-tieBreakScoreBand-1e-9 {
			band = append(band, it)
		}
	}

	sort.Slice(band, func(i, j int) bool {
		a, b := band[i], band[j]
		if a.hasTLRC != b.hasTLRC {
			return a.hasTLRC
		}
		if cmp := compareProviderPriority(a.providerID, b.providerID); cmp != 0 {
			return cmp < 0
		}
		if a.score != b.score {
			return a.score > b.score
		}
		return a.track.Ref < b.track.Ref
	})
	return band[0], true
}

// matchAuto 执行一次跨 provider 自动匹配（多轮检索 + 打分过滤 + Top-K 歌词核验 + 决胜）。
func (s *Service) matchAuto(ctx context.Context, source provider.Track, pq ParsedQuery) (verifiedCandidate, bool) {
	providers := s.lyricsProviderInstances()
	if len(providers) == 0 {
		return verifiedCandidate{}, false
	}

	queries := make([]string, 0, 1+len(pq.ExtraQueries))
	if q := strings.TrimSpace(pq.Query); q != "" {
		queries = append(queries, q)
	}
	for _, eq := range pq.ExtraQueries {
		if len(queries) >= 3 {
			break
		}
		if eq = strings.TrimSpace(eq); eq != "" {
			queries = append(queries, eq)
		}
	}
	if len(queries) == 0 {
		return verifiedCandidate{}, false
	}

	seenRefs := make(map[provider.TrackRef]struct{})
	for _, query := range queries {
		if ctx.Err() != nil {
			return verifiedCandidate{}, false
		}
		rawCandidates := s.searchAcrossProviders(ctx, providers, query, candidateSearchLimit)
		if len(rawCandidates) == 0 {
			continue
		}

		scored := make([]scoredCandidate, 0, len(rawCandidates))
		for _, cand := range rawCandidates {
			if _, dup := seenRefs[cand.Ref]; dup {
				continue
			}
			seenRefs[cand.Ref] = struct{}{}

			pid, _, err := cand.Ref.Split()
			if err != nil {
				continue
			}
			sc, ts, as, ds, accepted := scoreCandidate(source, pq, cand)
			if !accepted {
				continue
			}
			scored = append(scored, scoredCandidate{
				track:      cand,
				providerID: pid,
				score:      sc,
				titleSim:   ts,
				artistSim:  as,
				durScore:   ds,
			})
		}
		if len(scored) == 0 {
			continue
		}

		sort.Slice(scored, func(i, j int) bool {
			a, b := scored[i], scored[j]
			if a.score != b.score {
				return a.score > b.score
			}
			if cmp := compareProviderPriority(a.providerID, b.providerID); cmp != 0 {
				return cmp < 0
			}
			return a.track.Ref < b.track.Ref
		})

		if len(scored) > maxVerifyCandidates {
			scored = scored[:maxVerifyCandidates]
		}

		verified := s.verifyCandidates(ctx, scored)
		if best, ok := selectBestVerified(verified); ok {
			return best, true
		}
	}
	return verifiedCandidate{}, false
}

func (s *Service) searchAcrossProviders(ctx context.Context, providers []provider.Provider, query string, limit int) []provider.Track {
	type res struct {
		idx    int
		tracks []provider.Track
	}
	results := make([]res, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func(idx int, prov provider.Provider) {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
			defer cancel()
			tracks, err := prov.Search(pctx, query, limit, 0)
			if err != nil {
				if s.logger != nil {
					s.logger.Debug("lyrics auto-match provider search failed",
						"provider", prov.ID(), "query", query, "err", err)
				}
				return
			}
			results[idx] = res{idx: idx, tracks: tracks}
		}(i, p)
	}
	wg.Wait()

	total := 0
	for _, r := range results {
		total += len(r.tracks)
	}
	out := make([]provider.Track, 0, total)
	for _, r := range results {
		out = append(out, r.tracks...)
	}
	return out
}

func (s *Service) verifyCandidates(ctx context.Context, candidates []scoredCandidate) []verifiedCandidate {
	type item struct {
		vc verifiedCandidate
		ok bool
	}
	res := make([]item, len(candidates))
	var wg sync.WaitGroup

	for i, cand := range candidates {
		p, _, err := s.reg.ForRef(cand.track.Ref)
		if err != nil {
			continue
		}
		lp, ok := p.(provider.LyricsProvider)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(idx int, sc scoredCandidate, lprov provider.LyricsProvider) {
			defer wg.Done()
			lctx, cancel := context.WithTimeout(ctx, defaultSearchTimeout)
			defer cancel()
			lyr, err := lprov.Lyrics(lctx, sc.track.Ref)
			if err != nil {
				return
			}
			if !HasUsableLyrics(lyr.LRC) {
				return
			}
			res[idx] = item{
				vc: verifiedCandidate{
					scoredCandidate: sc,
					lyrics:          lyr,
					hasTLRC:         strings.TrimSpace(lyr.TLRC) != "",
				},
				ok: true,
			}
		}(i, cand, lp)
	}
	wg.Wait()

	verified := make([]verifiedCandidate, 0, len(candidates))
	for _, r := range res {
		if r.ok {
			verified = append(verified, r.vc)
		}
	}
	return verified
}

func titleSimilarity(a, b string) float64 {
	na := normalizeCompactText(a)
	nb := normalizeCompactText(b)
	if na == "" || nb == "" {
		return 0
	}
	best := stringSimilarity(na, nb)

	// 同时对比去括号后的纯歌名，避免候选带 "(Live)" / "(动画版)" 尾缀时分数掉太低。
	sa := normalizeCompactText(stripAllBrackets(a))
	sb := normalizeCompactText(stripAllBrackets(b))
	if sa != "" && sb != "" && (sa != na || sb != nb) {
		sim := stringSimilarity(sa, sb)
		// 仅当一方带括号时轻微折让 0.02，确保完全原样匹配优先于去括号匹配。
		if sim-0.02 > best {
			best = sim - 0.02
		}
	}
	return clamp01(best)
}

func artistSimilarity(a, b string) float64 {
	na := normalizeCompactText(a)
	nb := normalizeCompactText(b)
	if na == "" || nb == "" {
		return 0
	}
	best := stringSimilarity(na, nb)
	if best >= 0.99 {
		return best
	}

	partsA := splitArtistNames(a)
	partsB := splitArtistNames(b)
	for _, pa := range partsA {
		npa := normalizeCompactText(pa)
		if npa == "" {
			continue
		}
		for _, pb := range partsB {
			npb := normalizeCompactText(pb)
			if npb == "" {
				continue
			}
			sim := stringSimilarity(npa, npb)
			if sim > best {
				best = sim
			}
		}
	}
	return clamp01(best)
}

var artistSplitRe = regexp.MustCompile(`(?i)\s*(?:/|&|,|，|、|\+|×|\bfeat\.?\b|\bft\.?\b|\bwith\b)\s*`)

func splitArtistNames(s string) []string {
	raw := artistSplitRe.Split(s, -1)
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func stringSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}

	// 1. 归一化 Levenshtein 相似度
	dist := levenshteinRunes(ra, rb)
	maxLen := len(ra)
	if len(rb) > maxLen {
		maxLen = len(rb)
	}
	levSim := 1.0 - float64(dist)/float64(maxLen)

	// 2. 包含关系加权（针对主标题 + 副标题场景，要求短串至少 2 字且长度比 ≥ 0.45）
	var containSim float64
	shorter, longer := len(ra), len(rb)
	if shorter > longer {
		shorter, longer = longer, shorter
	}
	if shorter >= 2 && (strings.Contains(a, b) || strings.Contains(b, a)) {
		ratio := float64(shorter) / float64(longer)
		if ratio >= 0.45 {
			containSim = 0.80 + 0.16*ratio
		} else if shorter >= 3 {
			containSim = 0.55 + 0.40*ratio
		}
	}

	// 3. 字符 bigram Dice 相似度（对词序微调更鲁棒）
	diceSim := diceBigramRunes(ra, rb)

	best := levSim
	if containSim > best {
		best = containSim
	}
	if diceSim > best && maxLen >= 4 {
		// Dice 对较长串作为补充，但稍做保守缩放避免同字乱序虚高
		if scaled := 0.90 * diceSim; scaled > best {
			best = scaled
		}
	}
	return clamp01(best)
}

func levenshteinRunes(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	if len(a) < len(b) {
		a, b = b, a
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func diceBigramRunes(a, b []rune) float64 {
	if len(a) < 2 || len(b) < 2 {
		return 0
	}
	counts := make(map[[2]rune]int, len(a)-1)
	for i := 0; i < len(a)-1; i++ {
		counts[[2]rune{a[i], a[i+1]}]++
	}
	inter := 0
	for i := 0; i < len(b)-1; i++ {
		k := [2]rune{b[i], b[i+1]}
		if counts[k] > 0 {
			inter++
			counts[k]--
		}
	}
	return float64(2*inter) / float64((len(a)-1)+(len(b)-1))
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// normalizeCompactText 将文本归一化为小写、半角、常用繁转简、去标点去空格的紧凑串。
func normalizeCompactText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		// 全角 ASCII 转半角
		if r >= 0xFF01 && r <= 0xFF5E {
			r = r - 0xFEE0
		} else if r == 0x3000 {
			continue
		}
		if mapped, ok := tradToSimpMap[r]; ok {
			r = mapped
		}
		r = unicode.ToLower(r)
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// tradToSimpMap 覆盖高频华语/日系曲目与歌手名繁简字映射，避免引入重型第三方词库。
var tradToSimpMap = map[rune]rune{
	'愛': '爱', '說': '说', '讓': '让', '夢': '梦', '飛': '飞', '遺': '遗', '還': '还',
	'風': '风', '雲': '云', '聽': '听', '詞': '词', '樂': '乐', '純': '纯', '無': '无',
	'損': '损', '雙': '双', '語': '语', '體': '体', '師': '师', '華': '华', '國': '国',
	'粵': '粤', '臺': '台', '島': '岛', '歲': '岁', '戀': '恋', '淚': '泪', '願': '愿',
	'經': '经', '過': '过', '離': '离', '別': '别', '懷': '怀', '時': '时', '間': '间',
	'誰': '谁', '樣': '样', '麼': '么', '為': '为', '問': '问', '題': '题', '開': '开',
	'關': '关', '門': '门', '燈': '灯', '藍': '蓝', '紅': '红', '綠': '绿', '黃': '黄',
	'遠': '远', '長': '长', '輕': '轻', '靜': '静', '動': '动', '畫': '画', '寫': '写',
	'讀': '读', '譯': '译', '記': '记', '憶': '忆', '給': '给', '妳': '你', '們': '们',
	'這': '这', '個': '个', '來': '来', '後': '后', '裡': '里', '裏': '里', '邊': '边',
	'點': '点', '線': '线', '圓': '圆', '聲': '声', '響': '响', '節': '节', '劍': '剑',
	'龍': '龙', '鳳': '凤', '鳥': '鸟', '樹': '树', '葉': '叶', '陽': '阳', '陰': '阴',
	'霧': '雾', '電': '电', '劇': '剧', '場': '场', '館': '馆', '廳': '厅', '廣': '广',
	'東': '东', '萬': '万', '億': '亿', '隻': '只', '對': '对', '錯': '错', '實': '实',
	'虛': '虚', '滿': '满', '斷': '断', '續': '续', '終': '终', '結': '结', '選': '选',
	'擇': '择', '擁': '拥', '牽': '牵', '臉': '脸', '頭': '头', '髮': '发', '發': '发',
	'覺': '觉', '際': '际', '總': '总', '會': '会', '該': '该', '應': '应', '當': '当',
	'變': '变', '換': '换', '轉': '转', '輪': '轮', '迴': '回', '歸': '归', '帶': '带',
	'傷': '伤', '難': '难', '歡': '欢', '慶': '庆', '氣': '气', '溫': '温', '涼': '凉',
	'凍': '冻', '燒': '烧', '煙': '烟', '塵': '尘', '鐵': '铁', '鋼': '钢', '銀': '银',
	'錢': '钱', '鐘': '钟', '錶': '表', '鏡': '镜', '牆': '墙', '橋': '桥', '鎮': '镇',
	'鄉': '乡', '樓': '楼', '閣': '阁', '廟': '庙', '號': '号', '碼': '码', '網': '网',
	'絡': '络', '訊': '讯', '稱': '称', '讚': '赞', '賞': '赏', '獻': '献', '贈': '赠',
	'獨': '独', '單': '单', '簡': '简', '複': '复', '雜': '杂', '亂': '乱', '齊': '齐',
	'潔': '洁', '淨': '净', '優': '优', '麗': '丽', '艷': '艳', '豔': '艳', '壯': '壮',
	'觀': '观', '驚': '惊', '蹟': '迹', '跡': '迹', '悶': '闷', '煩': '烦', '憂': '忧',
	'鬱': '郁', '瘋': '疯', '癡': '痴', '聰': '聪', '藝': '艺', '術': '术', '戲': '戏',
	'調': '调', '韻': '韵', '詩': '诗', '賦': '赋', '聯': '联', '頌': '颂', '謠': '谣',
	'嘆': '叹', '詠': '咏', '聞': '闻', '見': '见', '視': '视', '觸': '触', '搖': '摇',
	'滾': '滚', '俠': '侠', '義': '义', '戰': '战', '爭': '争', '勝': '胜', '負': '负',
	'敗': '败', '榮': '荣', '輝': '辉', '燦': '灿', '爛': '烂', '閃': '闪', '爍': '烁',
	'滅': '灭', '燼': '烬', '揚': '扬', '飄': '飘', '蕩': '荡', '綻': '绽', '謝': '谢',
	'閉': '闭', '鎖': '锁', '鏈': '链', '鑰': '钥', '寶': '宝', '貝': '贝', '貴': '贵',
	'飾': '饰', '裝': '装', '妝': '妆', '顏': '颜', '繪': '绘', '錄': '录', '頻': '频',
	'暫': '暂', '躍': '跃', '歷': '历', '驛': '驿', '灣': '湾', '濱': '滨', '灘': '滩',
	'嶼': '屿', '峽': '峡', '嶺': '岭', '嶽': '岳', '險': '险', '寬': '宽', '闊': '阔',
	'蒼': '苍', '軌': '轨', '緣': '缘', '紀': '纪', '傳': '传', '話': '话', '謎': '谜',
	'傑': '杰', '倫': '伦', '鄧': '邓', '張': '张', '學': '学', '劉': '刘', '譚': '谭',
	'蓮': '莲', '趙': '赵', '羅': '罗', '蘇': '苏', '孫': '孙', '蕭': '萧', '亞': '亚',
	'軒': '轩', '瑋': '玮', '許': '许', '瀧': '泷', '謙': '谦', '陳': '陈', '貓': '猫',
	'車': '车', '買': '买', '園': '园', '澤': '泽', '將': '将', '暉': '晖', '倉': '仓',
	'質': '质', '專': '专', '輯': '辑', '製': '制', '監': '监', '編': '编',
	'現': '现', '彈': '弹', '鳴': '鸣', '與': '与', '盡': '尽',
	'傾': '倾', '訴': '诉', '抱': '抱', '舊': '旧',
}
