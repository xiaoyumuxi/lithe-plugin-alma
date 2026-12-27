package main

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Lithe-IDEA/Lithe-core-rust/shared/plugins/sdk/go/lithe"
)

// The SDK limits the complete serialized function result, not the
// unescaped sum of JSONL bytes.
const (
	maxResultBytes = 1 << 20
	maxPages       = 256
	databaseName   = "Library/Application Support/alma/chat_threads.db"
)

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

var (
	errSource = errors.New("invalid session source")
	errLimit  = errors.New("snapshot exceeds limit")
	errCursor = errors.New("invalid or expired cursor")
)

type sessionFile struct {
	Name      string `json:"name"`
	Content   string `json:"content,omitempty"`
	More      bool   `json:"more,omitempty"`
	Unchanged bool   `json:"unchanged,omitempty"`
}

type conversion struct {
	Files      []sessionFile `json:"files"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

func convert(params json.RawMessage, call *lithe.Context) (any, error) {
	ctx, cancel := context.WithTimeout(call.Cancellation().Context(), 50*time.Second)
	defer cancel()
	var result conversion
	err := errSource
	if call.Caller() == nil {
		var skipped uint64
		result, skipped, err = convertSource(ctx, params)
		if skipped > 0 {
			// Best effort; never names a record.
			_ = call.Diagnostics().Degraded(convertFunction, "alma.invalidUsage", skipped)
		}
	}
	if cancelled := call.CheckCancelled(); cancelled != nil {
		return nil, cancelled
	}
	if err == nil {
		return result, nil
	}
	code, en, zh := "alma.databaseRead", "Cannot read Alma conversations. Check access and retry.", "无法读取 Alma 对话，请检查权限后重试。"
	switch err {
	case errSource:
		code, en, zh = "alma.invalidSource", "Check the default Alma session source.", "请检查默认 Alma 会话来源。"
	case errLimit:
		code, en, zh = "alma.snapshotLimit", "Alma usage records exceed the snapshot limits.", "Alma 用量记录超过快照上限。"
	case errCursor:
		code, en, zh = "alma.invalidCursor", "Invalid or expired Alma cursor. Restart the sync.", "Alma 分页游标无效或已过期，请重新同步。"
	}
	if lang, _ := call.Backend().Locale(); strings.HasPrefix(strings.ToLower(lang), "zh") {
		return nil, lithe.NewPluginError(code, zh)
	}
	return nil, lithe.NewPluginError(code, en)
}

func convertSource(ctx context.Context, params json.RawMessage) (conversion, uint64, error) {
	var fields map[string]json.RawMessage
	var agent, source string
	var paths []string
	// Reject duplicate fields (including known keys) before decoding to maps.
	if !jsontext.Value(params).IsValid() || json.Unmarshal(params, &fields) != nil || len(fields) != 4 ||
		json.Unmarshal(fields["agentID"], &agent) != nil || agent != "alma" ||
		json.Unmarshal(fields["sourceID"], &source) != nil || !slices.Contains(sources, source) ||
		json.Unmarshal(fields["paths"], &paths) != nil || paths == nil || len(paths) > 1 {
		return conversion{}, 0, errSource
	}
	if err := ctx.Err(); err != nil {
		return conversion{}, 0, err
	}
	var known map[string]string
	var cursor string
	if raw, next := fields["cursor"]; next {
		if json.Unmarshal(raw, &cursor) != nil || !digestPattern.MatchString(cursor) || len(paths) != 1 {
			return conversion{}, 0, errCursor
		}
	} else {
		if json.Unmarshal(fields["known"], &known) != nil || known == nil || len(known) > maxFiles {
			return conversion{}, 0, errSource
		}
		for name, digest := range known {
			if !digestPattern.MatchString(digest) || !strings.HasSuffix(name, ".jsonl") || strings.ContainsAny(name, "/\\\x00") {
				return conversion{}, 0, errSource
			}
		}
	}
	// An authorized sync may match nothing. Do not discover a path ourselves.
	if len(paths) == 0 {
		return conversion{Files: []sessionFile{}}, 0, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || home == "/" || filepath.Clean(home) != home ||
		os.Geteuid() == 0 || os.Getuid() != os.Geteuid() || paths[0] != filepath.Join(home, databaseName) {
		return conversion{}, 0, errSource
	}
	if cursor != "" {
		page, err := pages.resume(source, cursor)
		return page, 0, err
	}
	// Bound concurrent SQLite scans and full-snapshot construction. Existing
	// cursors use a separate lock and need not wait for a new conversion.
	select {
	case building <- struct{}{}:
		defer func() { <-building }()
	case <-ctx.Done():
		return conversion{}, 0, ctx.Err()
	}
	path := paths[0]
	// macOS temporary HOME directories can use these two system aliases.
	// Never resolve a user-controlled symlink as an alternative source.
	for _, alias := range []string{"/var", "/tmp"} {
		if strings.HasPrefix(path, alias+"/") {
			if target, err := os.Readlink(alias); err == nil && target == "private"+alias {
				path = "/private" + path
			}
		}
	}
	chats, skipped, err := recent.read(ctx, path)
	if err != nil {
		return conversion{}, 0, err
	}
	files, err := snapshot(ctx, chats, source)
	if err != nil {
		return conversion{}, 0, err
	}
	page, err := pages.start(source, files, known)
	return page, skipped, err
}

// Check each component without following links. SQLite also opens with
// NOFOLLOW. A rollback journal is never needed for a clean read snapshot.
func inspect(path string) (os.FileInfo, bool, error) {
	if !filepath.IsAbs(path) {
		return nil, false, errSource
	}
	dir := "/"
	for _, part := range strings.Split(strings.TrimPrefix(filepath.Dir(path), "/"), "/") {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return nil, false, errSource
		}
	}
	var main os.FileInfo
	wal, shm := false, false
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || suffix == "-journal" {
			return nil, false, errSource
		}
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
			return nil, false, errSource
		}
		if suffix == "" {
			main = info
		} else if suffix == "-wal" {
			wal = true
		} else {
			shm = true
		}
	}
	if wal != shm {
		return nil, false, errRead
	}
	return main, wal, nil
}

// recentChats keeps what the messages said, as one sync reads the database once for each source and
// the next finds most of it unchanged. building allows one reader at a time.
type recentChats struct {
	mu      sync.Mutex
	parsed  map[string]parsed
	cleanup *time.Timer
}

const recentTTL = 10 * time.Minute

var recent recentChats

func (r *recentChats) read(ctx context.Context, path string) (map[string]*chat, uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	chats, now, skipped, err := readChats(ctx, path, r.parsed)
	if err != nil {
		return nil, 0, err
	}
	for _, c := range chats {
		c.arrange()
	}
	r.parsed = now
	if r.cleanup != nil {
		r.cleanup.Stop()
	}
	r.cleanup = time.AfterFunc(recentTTL, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.parsed = nil
	})
	return chats, skipped, nil
}
