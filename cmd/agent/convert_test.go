package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xiaoyumuxi/lithe-plugin-alma/internal/usage"
)

func source(t *testing.T, path string) []byte {
	t.Helper()
	data, err := json.Marshal(object{"agentID": "alma", "sourceID": "usage", "paths": []string{path}, "known": object{}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, databaseName)
	params := string(source(t, path))
	for _, invalid := range []string{
		`{}`, `{"agentID":"alma","sourceID":"usage"}`, `{"agentID":"alma","sourceID":"usage","paths":null}`,
		`{"agentID":"alma","sourceID":"usage","paths":[],"known":{},"known":{}}`,
		`{"agentID":"alma","sourceID":"usage","paths":[],"known":{"bad.jsonl":null}}`,
		`{"agentID":"alma","sourceID":"usage","paths":[{"path":"x"}],"known":{}}`,
		strings.Replace(params, "agentID", "agentId", 1), strings.Replace(params, "alma", "other", 1),
		strings.Replace(params, "usage", "other", 1), strings.Replace(params, "{", `{"extra":1,`, 1),
		strings.Replace(params, "]", `,"other"]`, 1), string(source(t, databaseName)),
		string(source(t, path+"-wal")), string(source(t, path+"\x00")),
		string(source(t, home+"/./"+databaseName)), string(source(t, home+"/../"+databaseName)),
		string(source(t, filepath.Join(t.TempDir(), databaseName))),
	} {
		if _, err := convertSource(t.Context(), []byte(invalid)); err != errSource {
			t.Fatalf("accepted invalid params: %s (%v)", invalid, err)
		}
	}
	result, err := convertSource(t.Context(), []byte(`{"agentID":"alma","sourceID":"usage","paths":[],"known":{}}`))
	if err != nil || result.Files == nil || len(result.Files) != 0 {
		t.Fatalf("empty discovery: %+v %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := convertSource(ctx, []byte(params)); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestRejectLinks(t *testing.T) {
	for _, suffix := range []string{"", "-shm", "-wal", "-journal"} {
		for kind, link := range map[string]func(string, string) error{"hard": os.Link, "symbolic": os.Symlink} {
			t.Run(kind+suffix, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				path := filepath.Join(home, databaseName)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				outside := filepath.Join(t.TempDir(), "elsewhere")
				if err := os.WriteFile(outside, []byte("not SQLite"), 0600); err != nil {
					t.Fatal(err)
				}
				if suffix != "" {
					if err := os.WriteFile(path, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := link(outside, path+suffix); err != nil {
					t.Fatal(err)
				}
				if _, err := convertSource(t.Context(), source(t, path)); err != errSource {
					t.Fatalf("linked file was not rejected before SQLite: %v", err)
				}
			})
		}
	}
}

func TestRejectLinkedAncestor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Symlink(t.TempDir(), filepath.Join(home, "Library")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, databaseName)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not SQLite"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := convertSource(t.Context(), source(t, path)); err != errSource {
		t.Fatalf("linked parent accepted: %v", err)
	}
}

func TestSnapshot(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	rows := snapshot{
		b: {{Session: b, Key: a, Time: 1}},
		a: {{Session: a, Key: b, Time: 2}, {Session: a, Key: a, Time: 2}, {Session: a, Key: b, Time: 1}},
	}
	batch, _, err := render(t.Context(), rows, nil, nil)
	if err != nil || len(batch) != 1 {
		t.Fatalf("small snapshot: %v", err)
	}
	out := batch[0]
	if len(out.Files) != 2 || out.Files[0].Name != "alma-"+a+".jsonl" || out.Files[1].Name != "alma-"+b+".jsonl" {
		t.Fatalf("unexpected files: %+v %v", out, err)
	}
	file := out.Files[0]
	lines := strings.Split(file.Content, "\n")
	if !utf8.ValidString(file.Content) || len(lines) != 5 || lines[4] != "" {
		t.Fatal("not LF-terminated UTF-8 JSONL")
	}
	h, ok := header(lines[0], file.Name)
	if !ok || h.First != 1 || h.Last != 2 || h.Digest != usage.Hash([]byte(strings.Join(lines[1:], "\n"))) {
		t.Fatal("invalid header")
	}
	for i, key := range []string{b, a, b} {
		var row usage.Record
		if json.Unmarshal([]byte(lines[i+1]), &row) != nil || row.Key != key || !row.Valid() {
			t.Fatal("unstable row order")
		}
	}
}

func TestAggregateLimitIncludesEscaping(t *testing.T) {
	rows := snapshot{}
	for thread := range 2 {
		id := fmt.Sprintf("%064x", thread)
		for i := range 2000 {
			rows[id] = append(rows[id], usage.Record{Session: id, Key: fmt.Sprintf("%064x", i+2000*thread), Time: 1})
		}
	}
	var raw, wire int
	for id, group := range rows {
		batch, _, err := render(t.Context(), snapshot{id: group}, nil, nil)
		if err != nil || len(batch) != 1 {
			t.Fatalf("expected one page: %v", err)
		}
		result := batch[0]
		data, err := json.Marshal(result.Files[0])
		if err != nil {
			t.Fatal(err)
		}
		raw += len(result.Files[0].Content)
		wire += len(data)
	}
	if raw >= maxResultBytes || wire <= maxResultBytes {
		t.Fatalf("invalid size fixture raw=%d wire=%d", raw, wire)
	}
	batch, _, err := render(t.Context(), rows, nil, nil)
	if err != nil || len(batch) != 2 {
		t.Fatalf("escaped data must span two pages: %v", err)
	}
	for _, page := range batch {
		page.NextCursor = strings.Repeat("a", 64)
		data, err := json.Marshal(page)
		if err != nil || len(data) >= 1<<20 || len(page.Files) != 1 {
			t.Fatal("oversized or incomplete page")
		}
	}
}
