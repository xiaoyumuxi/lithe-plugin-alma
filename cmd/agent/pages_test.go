package main

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func large(text string, size int) []byte {
	line := encodeLine(record{Type: "user", Text: strings.Repeat(text, 1000)})
	return []byte(strings.Repeat(string(line), size/len(line)))
}

func TestPagesJoinToTheWholeSnapshot(t *testing.T) {
	// Each is as large as it gets when it is quoted twice.
	files := []snapshotFile{{"a.jsonl", large(`"`, 2<<20)}, {"b.jsonl", large("<", 2<<20)}, {"c.jsonl", []byte("{}\n")}, {"d.jsonl", large("\\", 1<<20)}}
	var store pageStore
	page, err := store.start("one", files, map[string]string{"c.jsonl": digest([]byte("{}\n"))})
	got, open := map[string]string{}, ""
	for {
		if err != nil {
			t.Fatal(err)
		}
		if encoded, err := json.Marshal(page); err != nil || len(encoded) >= maxResultBytes {
			t.Fatalf("page of %d bytes: %v", len(encoded), err)
		}
		for _, file := range page.Files {
			if open != "" && file.Name != open {
				t.Fatal("a file was interrupted")
			}
			if open = ""; file.More {
				open = file.Name
			}
			if file.Unchanged != (file.Name == "c.jsonl") {
				t.Fatalf("%s unchanged: %v", file.Name, file.Unchanged)
			}
			got[file.Name] += file.Content
		}
		if page.NextCursor == "" {
			break
		}
		page, err = store.resume("one", page.NextCursor)
	}
	for _, file := range files {
		if file.name != "c.jsonl" && got[file.name] != string(file.data) {
			t.Fatalf("%s differs", file.name)
		}
	}
	if len(store.active) != 0 {
		t.Fatal("finished pages are still held")
	}
}

func TestCursorLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store pageStore
		files := []snapshotFile{{"a.jsonl", large("x", 4<<20)}}
		start := func() string {
			t.Helper()
			first, err := store.start("one", files, nil)
			if err != nil || first.NextCursor == "" || !first.Files[0].More {
				t.Fatalf("invalid first page: %v", err)
			}
			return first.NextCursor
		}
		old := start()
		live := start()
		var idle string
		for range maxPending - 1 {
			idle = start()
		}
		if _, err := store.resume("one", old); err != errCursor {
			t.Fatal("oldest snapshot not evicted")
		}
		if _, err := store.resume("two", live); err != errCursor {
			t.Fatal("cursor not bound to its source")
		}
		if _, err := store.resume("one", live); err != nil {
			t.Fatal(err)
		}
		if _, err := store.resume("one", live); err != errCursor {
			t.Fatal("cursor used twice")
		}
		time.Sleep(snapshotTTL) // synctest virtual clock
		synctest.Wait()
		if _, err := store.resume("one", idle); err != errCursor || len(store.active) != 0 {
			t.Fatal("expired state still available")
		}
	})
}
