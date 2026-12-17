package lyrics

import (
	"testing"

	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
)

func TestNormalizeCompactTextT2SAndHalfWidth(t *testing.T) {
	if got, want := normalizeCompactText("周杰倫 - 晴天！"), normalizeCompactText("周杰伦 晴天"); got != want {
		t.Fatalf("T2S/punctuation normalize mismatch: %q vs %q", got, want)
	}
	if got, want := normalizeCompactText("ＬＥＭＯＮ（米津玄師）"), normalizeCompactText("lemon米津玄师"); got != want {
		t.Fatalf("fullwidth/T2S normalize mismatch: %q vs %q", got, want)
	}
}

func TestScoreCandidateDurationAndAmbiguousOrder(t *testing.T) {
	source := provider.Track{
		Ref:        "bili:BV1score",
		Title:      "【1】稻香 - 周杰伦",
		Artist:     "搬运UP主",
		DurationMs: 223_000,
	}
	pq := CleanQuery(source)

	// 1. 互换序命中（原视频是 "歌名 - 歌手"）
	goodCand := provider.Track{
		Ref:        "ncm:185811",
		Title:      "稻香",
		Artist:     "周杰伦",
		DurationMs: 224_500, // 1.5s 差
	}
	score, _, _, _, ok := scoreCandidate(source, pq, goodCand)
	if !ok || score < 0.90 {
		t.Fatalf("expected ambiguous order exact match to pass with high score, got score=%.3f ok=%v", score, ok)
	}

	// 2. 时长差 > 30s 直接拒收（即使标题和歌手完全一致）
	wrongDur := goodCand
	wrongDur.DurationMs = 260_000 // +37s
	if _, _, _, _, ok := scoreCandidate(source, pq, wrongDur); ok {
		t.Fatalf("expected duration diff > 30s to be rejected")
	}

	// 3. 未知时长按中性分处理，仍可通过
	unknownDur := goodCand
	unknownDur.DurationMs = 0
	if s, _, _, _, ok := scoreCandidate(source, pq, unknownDur); !ok || s < autoMatchThreshold {
		t.Fatalf("expected unknown duration exact title+artist match to pass, got score=%.3f ok=%v", s, ok)
	}

	// 4. B 站未抽出歌手时，UP 主名与原唱不同不应误杀
	noArtistSource := provider.Track{
		Ref:        "bili:BV1noartist",
		Title:      "【4K无损】晴天 纯享版",
		Artist:     "不知名搬运号",
		DurationMs: 269_000,
	}
	noArtistPQ := CleanQuery(noArtistSource)
	qingtian := provider.Track{
		Ref:        "ncm:186016",
		Title:      "晴天",
		Artist:     "周杰伦",
		DurationMs: 269_500,
	}
	if s, _, _, _, ok := scoreCandidate(noArtistSource, noArtistPQ, qingtian); !ok || s < 0.95 {
		t.Fatalf("expected bili track without parsed artist to pass without UP-name penalty, got score=%.3f ok=%v", s, ok)
	}
}

func TestSelectBestVerifiedTieBreaking(t *testing.T) {
	// 1. 分差 ≤ 0.03 时，带 TLRC 优先于不带 TLRC（即使后者来自 ncm 且高 0.02）
	items := []verifiedCandidate{
		{
			scoredCandidate: scoredCandidate{
				track:      provider.Track{Ref: "ncm:100"},
				providerID: "ncm",
				score:      0.96,
			},
			hasTLRC: false,
		},
		{
			scoredCandidate: scoredCandidate{
				track:      provider.Track{Ref: "qq:200"},
				providerID: "qq",
				score:      0.94,
			},
			hasTLRC: true,
		},
	}
	best, ok := selectBestVerified(items)
	if !ok || best.track.Ref != "qq:200" {
		t.Fatalf("expected TLRC candidate qq:200 to win within 0.03 band, got %+v", best)
	}

	// 2. 同等 TLRC 且分差 ≤ 0.03 时，ncm 优先于 qq
	items2 := []verifiedCandidate{
		{
			scoredCandidate: scoredCandidate{
				track:      provider.Track{Ref: "qq:201"},
				providerID: "qq",
				score:      0.96,
			},
			hasTLRC: true,
		},
		{
			scoredCandidate: scoredCandidate{
				track:      provider.Track{Ref: "ncm:101"},
				providerID: "ncm",
				score:      0.94,
			},
			hasTLRC: true,
		},
	}
	best2, ok := selectBestVerified(items2)
	if !ok || best2.track.Ref != "ncm:101" {
		t.Fatalf("expected ncm:101 to win over qq:201 on equal TLRC within 0.03 band, got %+v", best2)
	}

	// 3. 超出 0.03 带宽时，高分候选胜出
	items3 := []verifiedCandidate{
		{
			scoredCandidate: scoredCandidate{
				track:      provider.Track{Ref: "ncm:102"},
				providerID: "ncm",
				score:      0.98,
			},
			hasTLRC: false,
		},
		{
			scoredCandidate: scoredCandidate{
				track:      provider.Track{Ref: "qq:202"},
				providerID: "qq",
				score:      0.90,
			},
			hasTLRC: true,
		},
	}
	best3, ok := selectBestVerified(items3)
	if !ok || best3.track.Ref != "ncm:102" {
		t.Fatalf("expected much higher scored ncm:102 to win outside 0.03 band, got %+v", best3)
	}
}
