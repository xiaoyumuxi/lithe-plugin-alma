package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Lithe-IDEA/Lithe-core-rust/shared/plugins/sdk/go/lithe"
	"local.yaoyao/alma-agent/internal/usage"
)

// The pinned SDK limits the complete serialized function result, not the
// unescaped sum of JSONL bytes. Never return a truncated replacement snapshot.
const maxResultBytes = 1 << 20
const databaseName = "Library/Application Support/alma/chat_threads.db"

var (
	errSource = errors.New("invalid usage source")
	errLimit  = errors.New("snapshot exceeds SDK limit")
)

type sessionFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type conversion struct {
	Files []sessionFile `json:"files"`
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
		code, en, zh = "alma.snapshotLimit", "Alma usage exceeds the 1 MiB response limit. No partial snapshot was returned.", "Alma 用量超过 1 MiB 响应上限，未返回部分快照。"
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
	if json.Unmarshal(params, &fields) != nil || len(fields) != 3 ||
		json.Unmarshal(fields["agentID"], &agent) != nil || agent != "alma" ||
		json.Unmarshal(fields["sourceID"], &source) != nil || source != "usage" ||
		json.Unmarshal(fields["paths"], &paths) != nil || paths == nil || len(paths) > 1 {
		return conversion{}, errSource
	}
	if err := ctx.Err(); err != nil {
		return conversion{}, err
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
	return render(ctx, rows)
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

func render(ctx context.Context, rows snapshot) (conversion, error) {
	result := conversion{Files: make([]sessionFile, 0, len(rows))}
	size := len(`{"files":[]}`)
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		if err := ctx.Err(); err != nil {
			return conversion{}, err
		}
		data, err := encode(rows[id])
		if err != nil {
			return conversion{}, err
		}
		file := sessionFile{Name: usage.Filename(id), Content: string(data)}
		encoded, err := json.Marshal(file)
		if err != nil {
			return conversion{}, err
		}
		if len(result.Files) > 0 {
			size++ // comma
		}
		size += len(encoded)
		if size > maxResultBytes {
			return conversion{}, errLimit
		}
		result.Files = append(result.Files, file)
	}
	return result, nil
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
