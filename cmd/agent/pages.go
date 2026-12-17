package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

const (
	// JSONL rows are already escaped. Allow a second layer of escaping
	// plus file metadata; measure the actual encoded item before packing.
	fragmentBytes = pageBudget/2 - 512
	pageBudget    = maxResultBytes - 512
	pageOverhead  = len(`{"files":[],"nextCursor":""}`) + 64
	maxPending    = 2
	snapshotTTL   = time.Minute
)

var (
	building = make(chan struct{}, 1)
	pages    pageStore
)

type pageBuilder struct {
	pages []conversion
	size  int
}

func (b *pageBuilder) append(file sessionFile) error {
	encoded, err := json.Marshal(file)
	if err != nil {
		return err
	}
	if pageOverhead+len(encoded) >= pageBudget {
		return errLimit
	}
	if b.size == 0 || b.size+1+len(encoded) >= pageBudget {
		if len(b.pages) >= maxPages {
			return errLimit
		}
		b.pages = append(b.pages, conversion{})
		b.size = pageOverhead
	} else {
		b.size++ // comma
	}
	page := &b.pages[len(b.pages)-1]
	page.Files = append(page.Files, file)
	b.size += len(encoded)
	if file.More {
		b.size = 0 // resume this file at the start of the next page
	}
	return nil
}

func (b *pageBuilder) add(name string, data []byte, unchanged bool) error {
	if unchanged {
		return b.append(sessionFile{Name: name, Unchanged: true})
	}
	for len(data) > 0 {
		n := bytes.LastIndexByte(data[:min(len(data), fragmentBytes)], '\n') + 1
		if n == 0 {
			return errLimit
		}
		if err := b.append(sessionFile{Name: name, Content: string(data[:n]), More: n < len(data)}); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func (b *pageBuilder) finish() []conversion {
	if len(b.pages) == 0 {
		return []conversion{{Files: []sessionFile{}}}
	}
	return b.pages
}

// Only alma/usage is accepted. Bind each single-use cursor to the exact
// authorized path as well. No open SQLite objects survive a first request.
type pending struct {
	path, cursor string
	remaining    []conversion
	expires      time.Time
	timer        *time.Timer
}

type pageStore struct {
	mu      sync.Mutex
	active  []*pending
	cache   map[string]fingerprint
	cleanup *time.Timer
}

func (s *pageStore) start(ctx context.Context, path string, rows snapshot, known map[string]string) (conversion, error) {
	s.mu.Lock()
	previous := s.cache
	s.mu.Unlock()
	batch, current, err := render(ctx, rows, known, previous)
	if err != nil {
		return conversion{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Only the last successful build's hashes and byte counts are cached.
	if s.cleanup != nil {
		s.cleanup.Stop()
	}
	s.cache = current
	var cleanup *time.Timer
	cleanup = time.AfterFunc(snapshotTTL, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cleanup == cleanup {
			s.cache = nil
			s.cleanup = nil
		}
	})
	s.cleanup = cleanup
	if len(batch) == 1 {
		return batch[0], nil
	}
	if len(s.active) == maxPending {
		s.remove(s.active[0])
	}
	p := &pending{path: path, remaining: batch, expires: time.Now().Add(snapshotTTL)}
	p.timer = time.AfterFunc(snapshotTTL, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.remove(p)
	})
	s.active = append(s.active, p)
	return s.take(p), nil
}

func (s *pageStore) resume(path, cursor string) (conversion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.active {
		if p.cursor == cursor && p.path == path {
			if !time.Now().Before(p.expires) {
				s.remove(p)
				break
			}
			return s.take(p), nil
		}
	}
	return conversion{}, errCursor
}

// Caller holds mu throughout lookup, consumption and cursor rotation.
func (s *pageStore) take(p *pending) conversion {
	page := p.remaining[0]
	p.remaining[0] = conversion{}
	p.remaining = p.remaining[1:]
	if len(p.remaining) == 0 {
		s.remove(p)
	} else {
		var token [32]byte
		rand.Read(token[:])
		p.cursor = hex.EncodeToString(token[:])
		page.NextCursor = p.cursor
	}
	return page
}

func (s *pageStore) remove(p *pending) {
	for i, item := range s.active {
		if item == p {
			p.timer.Stop()
			p.remaining = nil
			s.active = slices.Delete(s.active, i, i+1)
			return
		}
	}
}
