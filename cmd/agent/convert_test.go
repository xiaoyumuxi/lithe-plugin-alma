package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func source(t *testing.T, path string) []byte {
	t.Helper()
	data, err := json.Marshal(object{"agentID": "alma", "sourceID": "chats-1", "paths": []string{path}, "known": object{}})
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
		`{}`, `{"agentID":"alma","sourceID":"chats-1"}`, `{"agentID":"alma","sourceID":"chats-1","paths":null}`,
		`{"agentID":"alma","sourceID":"chats-1","paths":[],"known":{},"known":{}}`,
		`{"agentID":"alma","sourceID":"chats-1","paths":[],"known":{"bad.jsonl":null}}`,
		`{"agentID":"alma","sourceID":"chats-1","paths":[{"path":"x"}],"known":{}}`,
		strings.Replace(params, "agentID", "agentId", 1), strings.Replace(params, "alma", "other", 1),
		strings.Replace(params, "chats-1", "usage", 1), strings.Replace(params, "{", `{"extra":1,`, 1),
		strings.Replace(params, "]", `,"other"]`, 1), string(source(t, databaseName)),
		string(source(t, path+"-wal")), string(source(t, path+"\x00")),
		string(source(t, home+"/./"+databaseName)), string(source(t, home+"/../"+databaseName)),
		string(source(t, filepath.Join(t.TempDir(), databaseName))),
	} {
		if _, _, err := convertSource(t.Context(), []byte(invalid)); err != errSource {
			t.Fatalf("accepted invalid params: %s (%v)", invalid, err)
		}
	}
	result, _, err := convertSource(t.Context(), []byte(`{"agentID":"alma","sourceID":"chats-1","paths":[],"known":{}}`))
	if err != nil || result.Files == nil || len(result.Files) != 0 {
		t.Fatalf("empty discovery: %+v %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := convertSource(ctx, []byte(params)); err != context.Canceled {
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
				if _, _, err := convertSource(t.Context(), source(t, path)); err != errSource {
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
	if _, _, err := convertSource(t.Context(), source(t, path)); err != errSource {
		t.Fatalf("linked parent accepted: %v", err)
	}
}
