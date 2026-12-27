package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Lithe-IDEA/Lithe-core-rust/shared/plugins/sdk/go/lithe"
	"github.com/xiaoyumuxi/lithe-plugin-alma/internal/usage"
)

// The pinned SDK limits the complete serialized function result, not the
// unescaped sum of JSONL bytes. Never return a truncated replacement snapshot.
const (
	maxResultBytes   = 1 << 20
	maxFileBytes     = 8 << 20
	maxSnapshotBytes = 16 << 20
	maxFiles         = 4096
	maxPages         = 256
	databaseName     = "Library/Application Support/alma/chat_threads.db"
)

var (
	errSource = errors.New("invalid usage source")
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
	ctx, cancel := context.WithTimeout(call.Cancellation().Context(), 30*time.Second)
	defer cancel()
	var result conversion
	err := errSource
	if call.Caller() == nil {
		result, err = convertSource(ctx, params)
	}
	if cancelled := call.CheckCancelled(); cancelled != nil {
		return nil, cancelled
	}
	if err == nil {
		return result, nil
	}
	code, en, zh := "alma.databaseRead", "Cannot read Alma usage. Check access and retry.", "无法读取 Alma 用量，请检查权限后重试。"
	switch err {
	case errSource:
		code, en, zh = "alma.invalidSource", "Check the default Alma session source.", "请检查默认 Alma 会话来源。"
	case errLimit:
		code, en, zh = "alma.snapshotLimit", "Alma usage exceeds the snapshot limits. No partial snapshot was returned.", "Alma 用量超过快照上限，未返回部分快照。"
	case errCursor:
		code, en, zh = "alma.invalidCursor", "Invalid or expired Alma cursor. Restart the sync.", "Alma 分页游标无效或已过期，请重新同步。"
	case errData:
		code, en, zh = "alma.invalidUsage", "Check Alma usage data before retrying.", "请检查 Alma 用量数据后重试。"
	}
	if lang, _ := call.Backend().Locale(); strings.HasPrefix(strings.ToLower(lang), "zh") {
		return nil, lithe.NewPluginError(code, zh)
	}
	return nil, lithe.NewPluginError(code, en)
}

func convertSource(ctx context.Context, params json.RawMessage) (conversion, error) {
	var fields map[string]json.RawMessage
	var agent, source string
	var paths []string
	// Reject duplicate fields (including known keys) before decoding to maps.
	if !jsontext.Value(params).IsValid() || json.Unmarshal(params, &fields) != nil || len(fields) != 4 ||
		json.Unmarshal(fields["agentID"], &agent) != nil || agent != "alma" ||
		json.Unmarshal(fields["sourceID"], &source) != nil || source != "usage" ||
		json.Unmarshal(fields["paths"], &paths) != nil || paths == nil || len(paths) > 1 {
		return conversion{}, errSource
	}
	if err := ctx.Err(); err != nil {
		return conversion{}, err
	}
	var known map[string]string
	var cursor string
	if raw, next := fields["cursor"]; next {
		if json.Unmarshal(raw, &cursor) != nil || !usage.ID.MatchString(cursor) || len(paths) != 1 {
			return conversion{}, errCursor
		}
	} else {
		if json.Unmarshal(fields["known"], &known) != nil || known == nil || len(known) > maxFiles {
			return conversion{}, errSource
		}
		for name, digest := range known {
			if !usage.ID.MatchString(digest) || !strings.HasSuffix(name, ".jsonl") || strings.ContainsAny(name, "/\\\x00") {
				return conversion{}, errSource
			}
		}
	}
	// An authorized sync may match nothing. Do not discover a path ourselves.
	if len(paths) == 0 {
		return conversion{Files: []sessionFile{}}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || home == "/" || filepath.Clean(home) != home ||
		os.Geteuid() == 0 || os.Getuid() != os.Geteuid() || paths[0] != filepath.Join(home, databaseName) {
		return conversion{}, errSource
	}
	if cursor != "" {
		return pages.resume(paths[0], cursor)
	}
	// Bound concurrent SQLite scans and full-snapshot construction. Existing
	// cursors use a separate lock and need not wait for a new conversion.
	select {
	case building <- struct{}{}:
		defer func() { <-building }()
	case <-ctx.Done():
		return conversion{}, ctx.Err()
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
	rows, err := load(ctx, path)
	if err != nil {
		return conversion{}, err
	}
	return pages.start(ctx, paths[0], rows, known)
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

type fingerprint struct {
	rows   [sha256.Size]byte
	digest string
	size   int
}

// Hash all normalized fields in ledger order before sorting. A different
// read order can only miss the cache. Variable-length model names have a
// length prefix; session and key are fixed-width lowercase hex.
func rowHash(rows []usage.Record) [sha256.Size]byte {
	h := sha256.New()
	// Reuse one scratch row rather than allocating byte slices for each ID.
	buf := make([]byte, 0, 320)
	for _, row := range rows {
		buf = append(buf[:0], row.Session...)
		buf = append(buf, row.Key...)
		t := row.Tokens
		for _, n := range [...]int64{row.Time, t.Input, t.Output, t.Read, t.Write, t.Reasoning, int64(len(row.Model))} {
			buf = binary.LittleEndian.AppendUint64(buf, uint64(n))
		}
		buf = append(buf, row.Model...)
		h.Write(buf)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func render(ctx context.Context, rows snapshot, known map[string]string, previous map[string]fingerprint) ([]conversion, map[string]fingerprint, error) {
	if len(rows) > maxFiles {
		return nil, nil, errLimit
	}
	current := make(map[string]fingerprint, len(rows))
	var result pageBuilder
	total := 0
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		name := usage.Filename(id)
		fp := previous[name]
		sum := rowHash(rows[id])
		var data []byte
		if fp.digest == "" || fp.digest != known[name] || fp.rows != sum {
			var err error
			data, err = encode(rows[id])
			if err != nil {
				return nil, nil, err
			}
			fp = fingerprint{sum, usage.Hash(data), len(data)}
		}
		total += fp.size
		if fp.size > maxFileBytes || total > maxSnapshotBytes {
			return nil, nil, errLimit
		}
		current[name] = fp
		if err := result.add(name, data, known[name] == fp.digest); err != nil {
			return nil, nil, err
		}
	}
	return result.finish(), current, ctx.Err()
}

func encode(rows []usage.Record) ([]byte, error) {
	slices.SortFunc(rows, func(a, b usage.Record) int {
		if n := cmp.Compare(a.Time, b.Time); n != 0 {
			return n
		}
		return cmp.Compare(a.Key, b.Key)
	})
	var body, out bytes.Buffer
	e := json.NewEncoder(&body)
	for _, row := range rows {
		if err := e.Encode(row); err != nil {
			return nil, err
		}
	}
	h := usage.Header{Digest: usage.Hash(body.Bytes()), Session: rows[0].Session, First: rows[0].Time, Last: rows[len(rows)-1].Time}
	if err := json.NewEncoder(&out).Encode(h); err != nil {
		return nil, err
	}
	out.Write(body.Bytes())
	return out.Bytes(), nil
}
