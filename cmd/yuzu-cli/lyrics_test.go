package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLyricsCommandsRegisteredAndRouted(t *testing.T) {
	if _, ok := groupMeta["lyrics"]; !ok {
		t.Fatal("lyrics command group is not registered in groupMeta")
	}
	wantChildren := []string{"bind", "custom", "get", "list", "none", "offset", "reset", "search"}
	if got := groupChildren("lyrics"); !reflect.DeepEqual(got, wantChildren) {
		t.Fatalf("groupChildren(lyrics) = %#v, want %#v", got, wantChildren)
	}

	routes := []struct {
		args     []string
		wantRest []string
	}{
		{args: []string{"lyrics", "get", "bili:BV1xx"}, wantRest: []string{"bili:BV1xx"}},
		{args: []string{"lyrics", "search", "海阔天空"}, wantRest: []string{"海阔天空"}},
		{args: []string{"lyrics", "bind", "bili:BV1xx", "ncm:347230"}, wantRest: []string{"bili:BV1xx", "ncm:347230"}},
		{args: []string{"lyrics", "custom", "local:1", "song.lrc"}, wantRest: []string{"local:1", "song.lrc"}},
		{args: []string{"lyrics", "offset", "bili:BV1xx", "-500"}, wantRest: []string{"bili:BV1xx", "-500"}},
		{args: []string{"lyrics", "none", "local:1"}, wantRest: []string{"local:1"}},
		{args: []string{"lyrics", "reset", "bili:BV1xx"}, wantRest: []string{"bili:BV1xx"}},
		{args: []string{"lyrics", "list"}, wantRest: []string{}},
	}
	for _, tc := range routes {
		cmd, rest, ok := commandForArgs(tc.args)
		if !ok {
			t.Fatalf("commandForArgs(%v) not routed", tc.args)
		}
		if cmd.usage == "" {
			t.Fatalf("empty usage for %v", tc.args)
		}
		if !reflect.DeepEqual(rest, tc.wantRest) {
			t.Fatalf("rest for %v = %#v, want %#v", tc.args, rest, tc.wantRest)
		}
	}
}

func TestLyricsCommandsRejectMissingOrInvalidArgs(t *testing.T) {
	missing := []struct {
		name string
		args []string
	}{
		{name: "lyrics get"},
		{name: "lyrics search"},
		{name: "lyrics bind", args: []string{"bili:BV1xx"}},
		{name: "lyrics custom", args: []string{"local:1"}},
		{name: "lyrics offset", args: []string{"bili:BV1xx"}},
		{name: "lyrics none"},
		{name: "lyrics reset"},
	}
	for _, tc := range missing {
		t.Run(tc.name, func(t *testing.T) {
			err := commands[tc.name].run(tc.args)
			if err == nil {
				t.Fatal("expected usage error for missing args")
			}
			want := errUsage(tc.name).Error()
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err.Error(), want)
			}
		})
	}

	if err := commands["lyrics offset"].run([]string{"bili:BV1xx", "not-a-number"}); err == nil || !strings.Contains(err.Error(), "invalid offset_ms") {
		t.Fatalf("expected invalid offset_ms error, got %v", err)
	}
}

func TestParseFlagsFromHandlesNegativeOffsetsAndFlags(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	offsetFlag := fs.Int64("offset-ms", 0, "")
	rawFlag := fs.Bool("raw", false, "")

	pos, help, err := parseFlagsFrom([]string{"lyrics", "offset", "bili:BV1xx", "-500"}, fs)
	if err != nil || help {
		t.Fatalf("unexpected err=%v help=%v", err, help)
	}
	wantPos := []string{"lyrics", "offset", "bili:BV1xx", "-500"}
	if !reflect.DeepEqual(pos, wantPos) {
		t.Fatalf("positional = %#v, want %#v", pos, wantPos)
	}

	pos, help, err = parseFlagsFrom([]string{"lyrics", "bind", "bili:BV1xx", "ncm:347230", "-offset-ms", "-250", "-raw"}, fs)
	if err != nil || help {
		t.Fatalf("unexpected err=%v help=%v", err, help)
	}
	if *offsetFlag != -250 || !*rawFlag {
		t.Fatalf("offset=%d raw=%v, want -250 true", *offsetFlag, *rawFlag)
	}
	if !reflect.DeepEqual(pos, []string{"lyrics", "bind", "bili:BV1xx", "ncm:347230"}) {
		t.Fatalf("positional = %#v", pos)
	}
}

func TestRunLyricsGetSummaryAndRaw(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/lyrics" || r.URL.Query().Get("track_ref") != "bili:BV1xx" {
			t.Errorf("unexpected request %s %s", r.Method, r.RequestURI)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"type": "lrc",
			"lrc": "[00:01.00]Line 1\n[00:02.00]Line 2",
			"tlrc": "[00:01.00]第一行",
			"meta": {
				"source": "manual",
				"editable": true,
				"offset_ms": -300,
				"matched_track_ref": "ncm:347230",
				"matched_provider": "ncm",
				"matched_title": "海阔天空",
				"matched_artist": "Beyond",
				"matched_duration_ms": 326000,
				"updated_by": "u1",
				"updated_at": 1730000000000
			}
		}`)
	}))
	defer api.Close()

	var summary bytes.Buffer
	if err := runLyricsGet(context.Background(), api.URL, "tok", "bili:BV1xx", false, &summary); err != nil {
		t.Fatal(err)
	}
	got := summary.String()
	for _, want := range []string{"source:    manual", "ncm:347230", "offset_ms: -300", "lines:     2", "has_tlrc: true"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary output missing %q:\n%s", want, got)
		}
	}

	var raw bytes.Buffer
	if err := runLyricsGet(context.Background(), api.URL, "tok", "bili:BV1xx", true, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.String() != "[00:01.00]Line 1\n[00:02.00]Line 2\n" {
		t.Fatalf("raw output = %q", raw.String())
	}
}

func TestRunLyricsSearchFormatsCandidates(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/lyrics/search" {
			t.Errorf("path = %q", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("q") != "海阔天空" || q.Get("provider") != "all" || q.Get("limit") != "15" {
			t.Errorf("query = %v", q)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"query": "海阔天空",
			"providers": ["ncm", "qq"],
			"candidates": [
				{"track_ref": "ncm:347230", "provider": "ncm", "title": "海阔天空", "artist": "Beyond", "duration_ms": 326000},
				{"track_ref": "qq:001abc", "provider": "qq", "title": "海阔天空 (Live)", "artist": "Beyond", "duration_ms": 330000}
			]
		}`)
	}))
	defer api.Close()

	var out bytes.Buffer
	if err := runLyricsSearch(context.Background(), api.URL, "tok", "海阔天空", "all", 15, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"1.", "ncm", "ncm:347230", "海阔天空", "Beyond", "5:26", "2.", "qq", "qq:001abc", "5:30"} {
		if !strings.Contains(got, want) {
			t.Errorf("search output missing %q:\n%s", want, got)
		}
	}
}

func TestRunLyricsBindCustomOffsetNoneReset(t *testing.T) {
	dir := t.TempDir()
	lrcPath := filepath.Join(dir, "song.lrc")
	tlrcPath := filepath.Join(dir, "song_zh.lrc")
	if err := os.WriteFile(lrcPath, []byte("\uFEFF[00:01.00]Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tlrcPath, []byte("[00:01.00]你好\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPut:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			mode, _ := body["mode"].(string)
			calls = append(calls, "PUT:"+mode)
			switch mode {
			case "manual":
				if body["matched_track_ref"] != "ncm:347230" || body["offset_ms"] != float64(-500) {
					t.Errorf("unexpected bind body: %#v", body)
				}
				_, _ = fmt.Fprint(w, `{"type":"lrc","lrc":"[00:01.00]A","meta":{"source":"manual","editable":true,"offset_ms":-500,"matched_track_ref":"ncm:347230"}}`)
			case "custom":
				if body["lrc"] != "[00:01.00]Hello\n" || body["tlrc"] != "[00:01.00]你好\n" || body["offset_ms"] != float64(200) {
					t.Errorf("unexpected custom body: %#v", body)
				}
				_, _ = fmt.Fprint(w, `{"type":"lrc","lrc":"[00:01.20]Hello","tlrc":"[00:01.20]你好","meta":{"source":"custom","editable":true,"offset_ms":200}}`)
			case "offset":
				if body["offset_ms"] != float64(-150) {
					t.Errorf("unexpected offset body: %#v", body)
				}
				_, _ = fmt.Fprint(w, `{"type":"lrc","lrc":"[00:00.85]Hello","meta":{"source":"custom","editable":true,"offset_ms":-150}}`)
			case "none":
				_, _ = fmt.Fprint(w, `{"type":"none","lrc":"","meta":{"source":"none","editable":true,"offset_ms":0}}`)
			}
		case http.MethodDelete:
			rematch := r.URL.Query().Get("rematch")
			calls = append(calls, "DELETE:rematch="+rematch)
			if rematch == "true" {
				_, _ = fmt.Fprint(w, `{"type":"lrc","lrc":"[00:05.00]Re","meta":{"source":"auto","editable":true,"offset_ms":0,"matched_track_ref":"qq:xyz"}}`)
			} else {
				_, _ = fmt.Fprint(w, `{"ok":true,"track_ref":"bili:BV1xx"}`)
			}
		}
	}))
	defer api.Close()

	var buf bytes.Buffer
	if err := runLyricsBind(context.Background(), api.URL, "tok", "bili:BV1xx", "ncm:347230", -500, &buf); err != nil {
		t.Fatal(err)
	}
	if err := runLyricsCustom(context.Background(), api.URL, "tok", "local:1", lrcPath, tlrcPath, 200, &buf); err != nil {
		t.Fatal(err)
	}
	if err := runLyricsOffset(context.Background(), api.URL, "tok", "local:1", -150, &buf); err != nil {
		t.Fatal(err)
	}
	if err := runLyricsNone(context.Background(), api.URL, "tok", "local:1", &buf); err != nil {
		t.Fatal(err)
	}
	if err := runLyricsReset(context.Background(), api.URL, "tok", "bili:BV1xx", false, &buf); err != nil {
		t.Fatal(err)
	}
	if err := runLyricsReset(context.Background(), api.URL, "tok", "bili:BV1xx", true, &buf); err != nil {
		t.Fatal(err)
	}

	wantCalls := []string{"PUT:manual", "PUT:custom", "PUT:offset", "PUT:none", "DELETE:rematch=", "DELETE:rematch=true"}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %#v, want %#v", calls, wantCalls)
	}
	out := buf.String()
	for _, want := range []string{"bound: bili:BV1xx -> ncm:347230", "custom lyrics saved: local:1", "offset updated: local:1", "marked no lyrics: local:1", "reset: bili:BV1xx", "reset & rematched: bili:BV1xx", "qq:xyz"} {
		if !strings.Contains(out, want) {
			t.Errorf("combined output missing %q:\n%s", want, out)
		}
	}

	if err := runLyricsCustom(context.Background(), api.URL, "tok", "local:1", filepath.Join(dir, "missing.lrc"), "", 0, &buf); err == nil {
		t.Fatal("expected error for missing lrc file")
	}
}

func TestRunLyricsList(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/v1/lyrics/mappings" || q.Get("q") != "Beyond" || q.Get("mode") != "manual" || q.Get("limit") != "20" || q.Get("offset") != "10" {
			t.Errorf("unexpected request %s %s", r.Method, r.RequestURI)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"mappings": [
				{
					"source_track_ref": "bili:BV1xx",
					"source_title": "海阔天空 Live",
					"source_artist": "UP主",
					"mode": "manual",
					"matched_track_ref": "ncm:347230",
					"has_tlrc": true,
					"offset_ms": -300,
					"updated_at": 1730000000000
				}
			],
			"total": 11,
			"limit": 20,
			"offset": 10
		}`)
	}))
	defer api.Close()

	var out bytes.Buffer
	if err := runLyricsList(context.Background(), api.URL, "admin-tok", "Beyond", "manual", 20, 10, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"total: 11", "bili:BV1xx", "manual", "ncm:347230", "offset=-300", "tlrc=yes", "海阔天空 Live"} {
		if !strings.Contains(got, want) {
			t.Errorf("list output missing %q:\n%s", want, got)
		}
	}
}

func TestLyricsSearchDefaultsProviderAllAndLimit15(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var gotProvider, gotLimit, gotQuery string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotProvider = q.Get("provider")
		gotLimit = q.Get("limit")
		gotQuery = q.Get("q")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"query":"海阔天空","providers":["ncm","qq"],"candidates":[]}`)
	}))
	defer api.Close()

	if err := saveSession(cachedSession{Server: api.URL, Token: "cached-tok", Kind: "oidc"}); err != nil {
		t.Fatal(err)
	}
	prevServer := *server
	*server = api.URL
	t.Cleanup(func() { *server = prevServer })

	if err := commands["lyrics search"].run([]string{"海阔天空", "Beyond"}); err != nil {
		t.Fatal(err)
	}
	if gotProvider != "all" || gotLimit != "15" || gotQuery != "海阔天空 Beyond" {
		t.Fatalf("got provider=%q limit=%q q=%q, want all / 15 / 海阔天空 Beyond", gotProvider, gotLimit, gotQuery)
	}
}
