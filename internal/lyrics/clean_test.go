package lyrics

import (
	"slices"
	"testing"

	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
)

func TestCleanQueryRealWorldCases(t *testing.T) {
	tests := []struct {
		name              string
		track             provider.Track
		wantTitle         string
		wantArtist        string
		wantQuery         string
		wantExtraContains []string
		wantAmbiguous     bool
	}{
		{
			name: "bili_4k_mv_hires_bracket",
			track: provider.Track{
				Ref:    "bili:BV1a",
				Title:  "【4K60FPS】周杰伦 - 晴天 官方MV [Hi-Res无损音质]",
				Artist: "音乐搬运君",
			},
			wantTitle:         "晴天",
			wantArtist:        "周杰伦",
			wantQuery:         "晴天 周杰伦",
			wantExtraContains: []string{"晴天"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_jp_bookquote_and_english_alias",
			track: provider.Track{
				Ref:    "bili:BV1b",
				Title:  "【Hi-Res/FLAC】YOASOBI「アイドル」(Idol) Official Music Video 中日双语字幕",
				Artist: "某日音UP",
			},
			wantTitle:         "アイドル",
			wantArtist:        "YOASOBI",
			wantQuery:         "アイドル YOASOBI",
			wantExtraContains: []string{"アイドル", "Idol YOASOBI"},
			wantAmbiguous:     false,
		},
		{
			name: "bili_cn_bookquote_dolby_noise",
			track: provider.Track{
				Ref:    "bili:BV1c",
				Title:  "【纯享/动态歌词】陈奕迅《孤勇者》完整版 4K 杜比全景声",
				Artist: "音乐小站",
			},
			wantTitle:         "孤勇者",
			wantArtist:        "陈奕迅",
			wantQuery:         "孤勇者 陈奕迅",
			wantExtraContains: []string{"孤勇者"},
			wantAmbiguous:     false,
		},
		{
			name: "bili_fullwidth_parens_live_lyrics",
			track: provider.Track{
				Ref:    "bili:BV1d",
				Title:  "【高音质】告五人 - 给你一瓶魔法药水（附歌词/Live现场）",
				Artist: "滚石搬运",
			},
			wantTitle:         "给你一瓶魔法药水",
			wantArtist:        "告五人",
			wantQuery:         "给你一瓶魔法药水 告五人",
			wantExtraContains: []string{"给你一瓶魔法药水"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_4k_restore_bookquote",
			track: provider.Track{
				Ref:    "bili:BV1e",
				Title:  "林俊杰《江南》4K修复 官方MV 纯享版",
				Artist: "经典修复室",
			},
			wantTitle:         "江南",
			wantArtist:        "林俊杰",
			wantQuery:         "江南 林俊杰",
			wantExtraContains: []string{"江南"},
			wantAmbiguous:     false,
		},
		{
			name: "bili_jp_artist_en_title",
			track: provider.Track{
				Ref:    "bili:BV1f",
				Title:  "【中日双语/熟肉】米津玄師 - Lemon（Official MV）[1080P]",
				Artist: "字幕组",
			},
			wantTitle:         "Lemon",
			wantArtist:        "米津玄師",
			wantQuery:         "Lemon 米津玄師",
			wantExtraContains: []string{"Lemon"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_cover_title_first_bookquote",
			track: provider.Track{
				Ref:    "bili:BV1g",
				Title:  "【翻唱】《起风了》- 买辣椒也用券 (女声版/Cover)",
				Artist: "翻唱合集",
			},
			wantTitle:         "起风了",
			wantArtist:        "买辣椒也用券",
			wantQuery:         "起风了 买辣椒也用券",
			wantExtraContains: []string{"起风了"},
			wantAmbiguous:     false,
		},
		{
			name: "bili_fullwidth_bar_separator",
			track: provider.Track{
				Ref:    "bili:BV1h",
				Title:  "【1080P/无损】毛不易｜消愁（完整版/动态歌词）",
				Artist: "华语金曲",
			},
			wantTitle:         "消愁",
			wantArtist:        "毛不易",
			wantQuery:         "消愁 毛不易",
			wantExtraContains: []string{"消愁"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_preserve_meaningful_subtitle_paren",
			track: provider.Track{
				Ref:    "bili:BV1i",
				Title:  "RADWIMPS - スパークル (movie ver.) [FLAC/中日双语]",
				Artist: "君名粉丝",
			},
			wantTitle:         "スパークル (movie ver.)",
			wantArtist:        "RADWIMPS",
			wantQuery:         "スパークル (movie ver.) RADWIMPS",
			wantExtraContains: []string{"スパークル RADWIMPS", "スパークル"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_preserve_hyphen_in_artist_name",
			track: provider.Track{
				Ref:    "bili:BV1j",
				Title:  "A-Lin - 给我一个理由忘记（完整版）",
				Artist: "华语女声",
			},
			wantTitle:         "给我一个理由忘记",
			wantArtist:        "A-Lin",
			wantQuery:         "给我一个理由忘记 A-Lin",
			wantExtraContains: []string{"给我一个理由忘记"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_multip_numbered_part_inherits_album_artist",
			track: provider.Track{
				Ref:    "bili:BV1k?p=3",
				Title:  "03. 简单爱",
				Album:  "周杰伦 - 范特西 [FLAC无损全专]",
				Artist: "无损专辑UP",
			},
			wantTitle:         "简单爱",
			wantArtist:        "周杰伦",
			wantQuery:         "简单爱 周杰伦",
			wantExtraContains: []string{"简单爱"},
			wantAmbiguous:     false,
		},
		{
			name: "bili_multip_pure_part_number_fallback_to_album",
			track: provider.Track{
				Ref:    "bili:BV1l?p=1",
				Title:  "P1",
				Album:  "陈奕迅 - 十年【4K修复】",
				Artist: "老歌收藏",
			},
			wantTitle:         "十年",
			wantArtist:        "陈奕迅",
			wantQuery:         "十年 陈奕迅",
			wantExtraContains: []string{"十年"},
			wantAmbiguous:     true,
		},
		{
			name: "bili_multip_anthology_bracket_index_prefix",
			track: provider.Track{
				Ref:    "bili:BV1m?p=1",
				Title:  "【1】稻香 - 周杰伦",
				Album:  "【无损合集】华语经典金曲100首",
				Artist: "金曲合集UP",
			},
			wantTitle:         "周杰伦",
			wantArtist:        "稻香",
			wantQuery:         "周杰伦 稻香",
			wantExtraContains: []string{"周杰伦"},
			wantAmbiguous:     true,
		},
		{
			name: "local_structured_metadata_trusted_artist",
			track: provider.Track{
				Ref:    "local:uuid-001",
				Title:  "夜曲",
				Artist: "周杰伦",
				Album:  "十一月的萧邦",
			},
			wantTitle:         "夜曲",
			wantArtist:        "周杰伦",
			wantQuery:         "夜曲 周杰伦",
			wantExtraContains: []string{"夜曲"},
			wantAmbiguous:     false,
		},
		{
			name: "english_non_noise_parenthetical_preserved",
			track: provider.Track{
				Ref:    "bili:BV1n",
				Title:  "Taylor Swift - Red (Taylor's Version) [Official Audio]",
				Artist: "欧美音乐台",
			},
			wantTitle:         "Red (Taylor's Version)",
			wantArtist:        "Taylor Swift",
			wantQuery:         "Red (Taylor's Version) Taylor Swift",
			wantExtraContains: []string{"Red Taylor Swift", "Red"},
			wantAmbiguous:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CleanQuery(tc.track)
			if got.Title != tc.wantTitle {
				t.Errorf("Title = %q, want %q (full=%+v)", got.Title, tc.wantTitle, got)
			}
			if got.Artist != tc.wantArtist {
				t.Errorf("Artist = %q, want %q (full=%+v)", got.Artist, tc.wantArtist, got)
			}
			if got.Query != tc.wantQuery {
				t.Errorf("Query = %q, want %q", got.Query, tc.wantQuery)
			}
			if got.ambiguousOrder != tc.wantAmbiguous {
				t.Errorf("ambiguousOrder = %v, want %v", got.ambiguousOrder, tc.wantAmbiguous)
			}
			for _, wantExtra := range tc.wantExtraContains {
				if !slices.Contains(got.ExtraQueries, wantExtra) {
					t.Errorf("ExtraQueries = %v, expected to contain %q", got.ExtraQueries, wantExtra)
				}
			}
			if SuggestedQuery(tc.track) != tc.wantQuery {
				t.Errorf("SuggestedQuery = %q, want %q", SuggestedQuery(tc.track), tc.wantQuery)
			}
		})
	}
}
