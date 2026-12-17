package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestRESTGetLyrics(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodGet,
		requestURI: "/api/v1/lyrics?track_ref=bili%3ABV1xx411c7mD",
		token:      "listener-token",
		response: `{
			"type": "lrc",
			"lrc": "[00:10.00]Hello\n[00:20.00]World",
			"tlrc": "[00:10.00]你好\n[00:20.00]世界",
			"meta": {
				"source": "auto",
				"editable": true,
				"offset_ms": 500,
				"matched_track_ref": "ncm:347230",
				"matched_provider": "ncm",
				"matched_title": "海阔天空",
				"matched_artist": "Beyond",
				"matched_duration_ms": 326000,
				"suggested_query": "海阔天空 Beyond",
				"updated_by": "principal-1",
				"updated_at": 1730000000000
			}
		}`,
	})

	got, err := RESTGetLyrics(context.Background(), server.URL, "listener-token", "bili:BV1xx411c7mD")
	if err != nil {
		t.Fatal(err)
	}
	want := LyricsResponse{
		Type: "lrc",
		LRC:  "[00:10.00]Hello\n[00:20.00]World",
		TLRC: "[00:10.00]你好\n[00:20.00]世界",
		Meta: LyricsMeta{
			Source:            "auto",
			Editable:          true,
			OffsetMs:          500,
			MatchedTrackRef:   "ncm:347230",
			MatchedProvider:   "ncm",
			MatchedTitle:      "海阔天空",
			MatchedArtist:     "Beyond",
			MatchedDurationMs: 326000,
			SuggestedQuery:    "海阔天空 Beyond",
			UpdatedBy:         "principal-1",
			UpdatedAt:         1730000000000,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lyrics = %#v, want %#v", got, want)
	}
}

func TestRESTSearchLyrics(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodGet,
		requestURI: "/api/v1/lyrics/search?limit=10&provider=ncm&q=%E6%B5%B7%E9%98%94%E5%A4%A9%E7%A9%BA",
		token:      "req-token",
		response: `{
			"query": "海阔天空",
			"providers": ["ncm"],
			"candidates": [
				{
					"track_ref": "ncm:347230",
					"provider": "ncm",
					"title": "海阔天空",
					"artist": "Beyond",
					"album": "乐与怒",
					"duration_ms": 326000,
					"cover_url": "/api/v1/cover/ncm:347230"
				}
			]
		}`,
	})

	got, err := RESTSearchLyrics(context.Background(), server.URL, "req-token", "海阔天空", "", "ncm", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := LyricsSearchResponse{
		Query:     "海阔天空",
		Providers: []string{"ncm"},
		Candidates: []LyricsCandidate{
			{
				TrackRef:   "ncm:347230",
				Provider:   "ncm",
				Title:      "海阔天空",
				Artist:     "Beyond",
				Album:      "乐与怒",
				DurationMs: 326000,
				CoverURL:   "/api/v1/cover/ncm:347230",
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("search = %#v, want %#v", got, want)
	}
}

func TestRESTSearchLyricsByTrackRef(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodGet,
		requestURI: "/api/v1/lyrics/search?track_ref=bili%3ABV1xx",
		token:      "req-token",
		response:   `{"query":"自动清洗词","providers":["ncm","qq"],"candidates":[]}`,
	})

	got, err := RESTSearchLyrics(context.Background(), server.URL, "req-token", "", "bili:BV1xx", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Query != "自动清洗词" || len(got.Providers) != 2 || len(got.Candidates) != 0 {
		t.Fatalf("unexpected search response: %#v", got)
	}
}

func TestRESTBindLyrics(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodPut,
		requestURI: "/api/v1/lyrics",
		token:      "req-token",
		body: map[string]any{
			"track_ref":         "bili:BV1xx",
			"mode":              "manual",
			"matched_track_ref": "ncm:347230",
			"offset_ms":         float64(-250),
		},
		response: `{"type":"lrc","lrc":"[00:09.75]Hello","meta":{"source":"manual","editable":true,"offset_ms":-250,"matched_track_ref":"ncm:347230","matched_provider":"ncm"}}`,
	})

	got, err := RESTBindLyrics(context.Background(), server.URL, "req-token", "bili:BV1xx", "ncm:347230", -250)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.Source != "manual" || got.Meta.OffsetMs != -250 || got.Meta.MatchedTrackRef != "ncm:347230" {
		t.Fatalf("bind response = %#v", got)
	}
}

func TestRESTSetCustomLyrics(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodPut,
		requestURI: "/api/v1/lyrics",
		token:      "req-token",
		body: map[string]any{
			"track_ref": "local:track-1",
			"mode":      "custom",
			"lrc":       "[00:01.00]Line 1",
			"tlrc":      "[00:01.00]第一行",
			"offset_ms": float64(100),
		},
		response: `{"type":"lrc","lrc":"[00:01.10]Line 1","tlrc":"[00:01.10]第一行","meta":{"source":"custom","editable":true,"offset_ms":100}}`,
	})

	got, err := RESTSetCustomLyrics(context.Background(), server.URL, "req-token", "local:track-1", "[00:01.00]Line 1", "[00:01.00]第一行", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.Source != "custom" || got.TLRC != "[00:01.10]第一行" || got.Meta.OffsetMs != 100 {
		t.Fatalf("custom response = %#v", got)
	}
}

func TestRESTSetCustomLyricsOmitsEmptyTLRC(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodPut,
		requestURI: "/api/v1/lyrics",
		token:      "req-token",
		body: map[string]any{
			"track_ref": "local:track-1",
			"mode":      "custom",
			"lrc":       "[00:01.00]Line 1",
			"offset_ms": float64(0),
		},
		response: `{"type":"lrc","lrc":"[00:01.00]Line 1","meta":{"source":"custom","editable":true,"offset_ms":0}}`,
	})

	got, err := RESTSetCustomLyrics(context.Background(), server.URL, "req-token", "local:track-1", "[00:01.00]Line 1", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != "lrc" || got.TLRC != "" {
		t.Fatalf("custom response = %#v", got)
	}
}

func TestRESTMarkNoLyrics(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodPut,
		requestURI: "/api/v1/lyrics",
		token:      "req-token",
		body: map[string]any{
			"track_ref": "local:bgm-1",
			"mode":      "none",
		},
		response: `{"type":"none","lrc":"","meta":{"source":"none","editable":true,"offset_ms":0}}`,
	})

	got, err := RESTMarkNoLyrics(context.Background(), server.URL, "req-token", "local:bgm-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != "none" || got.Meta.Source != "none" {
		t.Fatalf("mark none response = %#v", got)
	}
}

func TestRESTSetLyricsOffsetZeroIncluded(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodPut,
		requestURI: "/api/v1/lyrics",
		token:      "req-token",
		body: map[string]any{
			"track_ref": "bili:BV1xx",
			"mode":      "offset",
			"offset_ms": float64(0),
		},
		response: `{"type":"lrc","lrc":"[00:10.00]Hello","meta":{"source":"manual","editable":true,"offset_ms":0}}`,
	})

	got, err := RESTSetLyricsOffset(context.Background(), server.URL, "req-token", "bili:BV1xx", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.OffsetMs != 0 {
		t.Fatalf("offset response = %#v", got)
	}
}

func TestRESTResetLyricsWithoutRematch(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodDelete,
		requestURI: "/api/v1/lyrics?track_ref=bili%3ABV1xx",
		token:      "req-token",
		response:   `{"ok":true,"track_ref":"bili:BV1xx"}`,
	})

	got, err := RESTResetLyrics(context.Background(), server.URL, "req-token", "bili:BV1xx", false)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("expected nil response when rematch=false, got %#v", got)
	}
}

func TestRESTResetLyricsWithRematch(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodDelete,
		requestURI: "/api/v1/lyrics?rematch=true&track_ref=bili%3ABV1xx",
		token:      "req-token",
		response:   `{"type":"lrc","lrc":"[00:05.00]Rematched","meta":{"source":"auto","editable":true,"offset_ms":0,"matched_track_ref":"qq:abc"}}`,
	})

	got, err := RESTResetLyrics(context.Background(), server.URL, "req-token", "bili:BV1xx", true)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Meta.Source != "auto" || got.Meta.MatchedTrackRef != "qq:abc" {
		t.Fatalf("rematch response = %#v", got)
	}
}

func TestRESTListLyricsMappings(t *testing.T) {
	server := expectREST(t, restExpectation{
		method:     http.MethodGet,
		requestURI: "/api/v1/lyrics/mappings?limit=20&mode=manual&offset=40&q=Beyond",
		token:      "admin-token",
		response: `{
			"mappings": [
				{
					"source_track_ref": "bili:BV1xx",
					"source_title": "海阔天空 Live",
					"source_artist": "UP主",
					"mode": "manual",
					"matched_track_ref": "ncm:347230",
					"matched_provider": "ncm",
					"matched_title": "海阔天空",
					"matched_artist": "Beyond",
					"matched_duration_ms": 326000,
					"has_tlrc": true,
					"offset_ms": -300,
					"updated_by": "admin-1",
					"updated_at": 1730000000000
				}
			],
			"total": 41,
			"limit": 20,
			"offset": 40
		}`,
	})

	got, err := RESTListLyricsMappings(context.Background(), server.URL, "admin-token", "Beyond", "manual", 20, 40)
	if err != nil {
		t.Fatal(err)
	}
	want := LyricsMappingsResponse{
		Mappings: []LyricsMappingSummary{
			{
				SourceTrackRef:    "bili:BV1xx",
				SourceTitle:       "海阔天空 Live",
				SourceArtist:      "UP主",
				Mode:              "manual",
				MatchedTrackRef:   "ncm:347230",
				MatchedProvider:   "ncm",
				MatchedTitle:      "海阔天空",
				MatchedArtist:     "Beyond",
				MatchedDurationMs: 326000,
				HasTLRC:           true,
				OffsetMs:          -300,
				UpdatedBy:         "admin-1",
				UpdatedAt:         1730000000000,
			},
		},
		Total:  41,
		Limit:  20,
		Offset: 40,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mappings = %#v, want %#v", got, want)
	}
}

func TestRESTLyricsPropagatesServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"bad_request","message":"provider has native lyrics support"}}`))
	}))
	defer srv.Close()

	_, err := RESTMarkNoLyrics(context.Background(), srv.URL, "req-token", "ncm:347230")
	if err == nil || !strings.Contains(err.Error(), "bad_request") {
		t.Fatalf("expected bad_request error, got %v", err)
	}
}
