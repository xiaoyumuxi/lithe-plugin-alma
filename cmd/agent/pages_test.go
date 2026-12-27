package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xiaoyumuxi/lithe-plugin-alma/internal/usage"
)

func sessionRows(id string, n int) []usage.Record {
	rows := make([]usage.Record, n)
	for i := range rows {
		rows[i] = usage.Record{Session: id, Key: fmt.Sprintf("%064x", i), Time: int64(i + 1)}
	}
	return rows
}

func BenchmarkRefresh(b *testing.B) {
	id := strings.Repeat("a", 64)
	rows := snapshot{id: sessionRows(id, 6000)}
	_, previous, err := render(b.Context(), rows, nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	name := usage.Filename(id)
	known := map[string]string{name: previous[name].digest}
	for _, tc := range []struct {
		name  string
		cache map[string]fingerprint
	}{{"cold", nil}, {"cached", previous}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				batch, _, err := render(b.Context(), rows, known, tc.cache)
				if err != nil || len(batch) != 1 || !batch[0].Files[0].Unchanged {
					b.Fatal("reuse failed", err)
				}
			}
		})
	}
}

func TestCursorLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store pageStore
		id := strings.Repeat("a", 64)
		rows := snapshot{id: sessionRows(id, 6000)}
		start := func() string {
			t.Helper()
			first, err := store.start(t.Context(), "one", rows, nil)
			if err != nil || len(first.NextCursor) == 0 || len(first.NextCursor) > 128 || !first.Files[0].More {
				t.Fatalf("invalid first page: %v", err)
			}
			return first.NextCursor
		}
		old, live, idle := start(), start(), start()
		if _, err := store.resume("one", old); err != errCursor {
			t.Fatal("oldest snapshot not evicted")
		}
		if _, err := store.resume("two", live); err != errCursor {
			t.Fatal("cursor not bound to source path")
		}
		results := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := store.resume("one", live)
				results <- err
			}()
		}
		a, b := <-results, <-results
		if !(a == nil && b == errCursor || a == errCursor && b == nil) {
			t.Fatalf("expected one winner: %v, %v", a, b)
		}
		time.Sleep(snapshotTTL) // synctest virtual clock, not a wall-clock wait
		synctest.Wait()
		if _, err := store.resume("one", idle); err != errCursor || len(store.active) != 0 || store.cache != nil {
			t.Fatal("expired state still available")
		}
	})
}

func TestFileAndPageCount(t *testing.T) {
	rows := make(snapshot)
	for i := range 4096 {
		id := fmt.Sprintf("%064x", i)
		rows[id] = sessionRows(id, 1)
	}
	batch, _, err := render(t.Context(), rows, nil, nil)
	if err != nil || len(batch) < 2 {
		t.Fatalf("expected multiple pages at file limit: %v", err)
	}
	count := 0
	for _, page := range batch {
		page.NextCursor = strings.Repeat("a", 64)
		wire, err := json.Marshal(page)
		if err != nil || len(wire) >= 1<<20 {
			t.Fatalf("invalid page: %v", err)
		}
		for _, f := range page.Files {
			if f.More || f.Name != fmt.Sprintf("alma-%064x.jsonl", count) {
				t.Fatal("missing or reordered file")
			}
			count++
		}
	}
	if count != 4096 {
		t.Fatal(count)
	}
	rows[strings.Repeat("f", 64)] = nil
	if batch, _, err := render(t.Context(), rows, nil, nil); err != errLimit || batch != nil {
		t.Fatal("accepted file 4097")
	}
	var builder pageBuilder
	fragment := sessionFile{Name: "a.jsonl", Content: "{}\n", More: true}
	for range 256 {
		if err := builder.append(fragment); err != nil {
			t.Fatal(err)
		}
	}
	if err := builder.append(fragment); err != errLimit {
		t.Fatal("accepted page 257")
	}
}

func TestByteLimitsIncludeReusedFiles(t *testing.T) {
	// The header and all rows have fixed-width IDs. Pad the last few rows
	// with valid model names to hit the exact 8 MiB boundary.
	rows := make(snapshot)
	for _, letter := range []string{"a", "b"} {
		id := strings.Repeat(letter, 64)
		group := sessionRows(id, 33000)
		data, err := encode(group)
		if err != nil {
			t.Fatal(err)
		}
		remaining := (8 << 20) - len(data)
		for i := 0; remaining > 0; i++ {
			n := min(120, remaining-len(`,"model":""`))
			if n <= 0 {
				t.Fatal("invalid padding fixture")
			}
			group[i].Model = strings.Repeat("m", n)
			remaining -= n + len(`,"model":""`)
		}
		rows[id] = group
	}
	batch, cache, err := render(t.Context(), rows, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[string]int{}
	for _, page := range batch {
		for _, f := range page.Files {
			sizes[f.Name] += len(f.Content)
		}
	}
	known := map[string]string{}
	for name, fp := range cache {
		if sizes[name] != 8<<20 {
			t.Fatal(sizes)
		}
		known[name] = fp.digest
	}
	id := strings.Repeat("c", 64)
	rows[id] = sessionRows(id, 1)
	if batch, _, err := render(t.Context(), rows, known, cache); err != errLimit || batch != nil {
		t.Fatal("reused files did not count against total")
	}
	a := strings.Repeat("a", 64)
	// Changing one digit to two exceeds the per-file limit by exactly one.
	rows[a][0].Tokens.Input = 10
	if batch, _, err := render(t.Context(), snapshot{a: rows[a]}, known, cache); err != errLimit || batch != nil {
		t.Fatal("accepted oversized file")
	}
}
