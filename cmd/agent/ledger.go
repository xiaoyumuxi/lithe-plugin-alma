package main

/*
#cgo LDFLAGS: -lsqlite3
#include <stdlib.h>
#include <sqlite3.h>
#include <string.h>
#include <pthread.h>

// Even a read-only SQLite connection normally opens its WAL with CREATE
// and READWRITE. Restrict this private VFS to existing read-only handles.
static sqlite3_vfs readonly_vfs;
static int vfs_result = SQLITE_ERROR;
static pthread_once_t registered = PTHREAD_ONCE_INIT;
static int readonly_open(sqlite3_vfs *vfs, const char *name, sqlite3_file *file,
                         int flags, int *out) {
    if (!name || !(flags & (SQLITE_OPEN_MAIN_DB | SQLITE_OPEN_WAL))) {
        file->pMethods = NULL;
        return SQLITE_CANTOPEN;
    }
    flags &= ~(SQLITE_OPEN_CREATE | SQLITE_OPEN_READWRITE);
    flags |= SQLITE_OPEN_READONLY | SQLITE_OPEN_NOFOLLOW;
    sqlite3_vfs *base = sqlite3_vfs_find("unix");
    return base->xOpen(base, name, file, flags, out);
}
static int readonly_delete(sqlite3_vfs *vfs, const char *path, int sync) {
    return SQLITE_READONLY;
}
static void register_readonly(void) {
    sqlite3_vfs *base = sqlite3_vfs_find("unix");
    if (!base) return;
    readonly_vfs = *base;
    readonly_vfs.zName = "alma-readonly";
    readonly_vfs.xOpen = readonly_open;
    readonly_vfs.xDelete = readonly_delete;
    vfs_result = sqlite3_vfs_register(&readonly_vfs, 0);
}
static int open_readonly(const char *uri, sqlite3 **db) {
    pthread_once(&registered, register_readonly);
    if (vfs_result != SQLITE_OK) return vfs_result;
    return sqlite3_open_v2(uri, db, SQLITE_OPEN_READONLY | SQLITE_OPEN_NOFOLLOW |
                           SQLITE_OPEN_URI | SQLITE_OPEN_PRIVATECACHE, readonly_vfs.zName);
}

// Even a view masquerading as a ledger may not read another table.
static int access_check(void *unused, int op, const char *table, const char *column,
                        const char *db, const char *via) {
    if (via) return SQLITE_DENY;
    if (op == SQLITE_SELECT || op == SQLITE_FUNCTION) return SQLITE_OK;
    if (op != SQLITE_READ || !table || !column) return SQLITE_DENY;
    if (!strcmp(table, "chat_threads")) {
        return (!strcmp(column, "id") || !strcmp(column, "title") ||
                !strcmp(column, "metadata") || !strcmp(column, "is_incognito")) ? SQLITE_OK : SQLITE_DENY;
    }
    return (!strcmp(table, "usage_records") || !strcmp(table, "aux_usage_records")) ? SQLITE_OK : SQLITE_DENY;
}
static int restrict_tables(sqlite3 *db) {
    return sqlite3_set_authorizer(db, access_check, NULL);
}
*/
import "C"

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"time"
	"unsafe"

	"github.com/xiaoyumuxi/lithe-plugin-alma/internal/usage"
)

var (
	errRead = errors.New("unreadable database")
	errData = errors.New("invalid usage data")
)

// Never display provider IDs, arbitrary free text, or malformed model names.
func modelName(name, provider string) string {
	name = strings.TrimSpace(name)
	if strings.HasPrefix(name, "plugin:") {
		provider = "plugin"
	} else if provider == "" || !strings.HasPrefix(name, provider+":") {
		provider, _, _ = strings.Cut(name, ":")
	}
	if rest, ok := strings.CutPrefix(name, provider+":"); ok {
		name = rest
		if provider == "plugin" {
			parts := strings.SplitN(rest, ":", 3)
			if len(parts) != 3 {
				return ""
			}
			name = parts[2]
		}
	}
	if !usage.Model.MatchString(name) {
		return ""
	}
	return name
}

// This query deliberately never joins messages. The two ledgers have one row
// per charge, not one row per message part. Only thread-linked usage counts.
const ledger = `SELECT u.id, u.thread_id, u.timestamp, u.model, u.provider_id,
 u.input_tokens, u.output_tokens, u.cached_input_tokens,
 u.cache_write_input_tokens, u.reasoning_tokens FROM `
const eligible = ` u JOIN chat_threads t ON t.id = u.thread_id
 WHERE t.id <> '' AND t.is_incognito = 0
 AND instr(trim(COALESCE(t.title, '')), '⏰ Cron:') <> 1
 AND CASE WHEN t.metadata IS NULL OR t.metadata = '' THEN 1
          WHEN json_valid(t.metadata) THEN json_type(t.metadata)='object' AND COALESCE(json_extract(t.metadata,'$.isCron'), 0) = 0
          ELSE 0 END`

func statement(db *C.sqlite3, query string) (*C.sqlite3_stmt, error) {
	text := C.CString(query)
	defer C.free(unsafe.Pointer(text))
	var stmt *C.sqlite3_stmt
	if C.sqlite3_prepare_v2(db, text, -1, &stmt, nil) != C.SQLITE_OK {
		return nil, errRead
	}
	return stmt, nil
}

type snapshot map[string][]usage.Record

func load(ctx context.Context, path string) (snapshot, error) {
	var r snapshot
	before, wal, err := inspect(path)
	if err != nil {
		return nil, err
	}
	// Never allow URI parameters from HOME. Live WAL needs SQLite locking
	// and a read-only shared index. A closed WAL database has no sidecars;
	// opening it normally would try to create them. Recheck after reading.
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&readonly_shm=1"}
	if !wal {
		uri.RawQuery += "&immutable=1"
	}
	file := C.CString(uri.String())
	defer C.free(unsafe.Pointer(file))
	var db *C.sqlite3
	rc := C.open_readonly(file, &db)
	if db != nil {
		defer C.sqlite3_close(db)
	}
	if rc != C.SQLITE_OK || C.sqlite3_busy_timeout(db, 1000) != C.SQLITE_OK {
		return r, errRead
	}
	// Reject pathological input values before copying fields into Go.
	C.sqlite3_limit(db, C.SQLITE_LIMIT_LENGTH, 8<<20)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		C.sqlite3_interrupt(db)
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
		}
	}()
	// Pin the schema check and both ledgers to the same snapshot. Closing
	// the connection ends this read transaction, even on cancellation.
	for _, sql := range []string{"PRAGMA temp_store=MEMORY", "PRAGMA query_only=ON", "PRAGMA trusted_schema=OFF", "BEGIN"} {
		stmt, err := statement(db, sql)
		if err != nil {
			return r, err
		}
		rc = C.sqlite3_step(stmt)
		C.sqlite3_finalize(stmt)
		if rc != C.SQLITE_DONE {
			return r, errRead
		}
	}
	check, err := statement(db, `SELECT 1 FROM sqlite_master WHERE type='table' AND name='aux_usage_records'`)
	if err != nil {
		return r, err
	}
	rc = C.sqlite3_step(check)
	C.sqlite3_finalize(check)
	tables := []string{"usage_records"}
	if rc == C.SQLITE_ROW {
		tables = append(tables, "aux_usage_records")
	} else if rc != C.SQLITE_DONE {
		return r, errRead
	}
	if C.restrict_tables(db) != C.SQLITE_OK {
		return nil, errRead
	}
	r = make(snapshot)
	seen := make(map[string]usage.Record)
	for _, table := range tables {
		stmt, err := statement(db, ledger+table+eligible)
		if err != nil {
			return nil, err
		}
		err = r.scan(ctx, stmt, table, seen)
		C.sqlite3_finalize(stmt)
		if err != nil {
			return nil, err
		}
	}
	after, active, err := inspect(path)
	if err != nil || !os.SameFile(before, after) || wal != active ||
		(!wal && (before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()))) {
		return nil, errRead
	}
	return r, ctx.Err()
}

func (r snapshot) scan(ctx context.Context, stmt *C.sqlite3_stmt, table string, seen map[string]usage.Record) error {
	text := func(i C.int) string {
		p := C.sqlite3_column_text(stmt, i)
		return C.GoStringN((*C.char)(unsafe.Pointer(p)), C.sqlite3_column_bytes(stmt, i))
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		switch C.sqlite3_step(stmt) {
		case C.SQLITE_DONE:
			return nil
		case C.SQLITE_ROW:
		default:
			return errRead
		}
		at, err := time.Parse(time.RFC3339Nano, text(2))
		if err != nil {
			return errData
		}
		id, thread := text(0), text(1)
		if id == "" || thread == "" {
			return errData
		}
		var tokens [5]int64
		for i := range tokens {
			col := C.int(i + 5)
			kind := C.sqlite3_column_type(stmt, col)
			tokens[i] = int64(C.sqlite3_column_int64(stmt, col))
			if (kind != C.SQLITE_INTEGER && kind != C.SQLITE_NULL) || tokens[i] < 0 || tokens[i] > 1<<50 {
				return errData
			}
		}
		input, output, read, write, reasoning := tokens[0], tokens[1], tokens[2], tokens[3], tokens[4]
		if read+write > input {
			return errData
		}
		// Some providers report reasoning tokens a few tokens above the output
		// count, for example when output is capped at max_tokens. Alma counts
		// reasoning inside output, so clamp it instead of rejecting the snapshot.
		if reasoning > output {
			reasoning = output
		}
		rec := usage.Record{
			Session: usage.Hash([]byte("thread\x00" + thread)),
			Key:     usage.Hash([]byte(table + "\x00" + id)),
			Time:    at.UnixMilli(), Model: strings.Clone(modelName(text(3), text(4))),
			Tokens: usage.Tokens{Input: input - read - write, Output: output, Read: read, Write: write, Reasoning: reasoning},
		}
		if !rec.Valid() {
			return errData
		}
		if old, ok := seen[rec.Key]; ok {
			if old != rec {
				return errData
			}
			continue
		}
		// Conservative early bounds; render counts the exact JSONL bytes,
		// including the header and even files omitted from the wire.
		const minRowBytes = 240
		if len(seen) >= maxSnapshotBytes/minRowBytes || len(r[rec.Session]) >= maxFileBytes/minRowBytes ||
			(len(r) >= maxFiles && r[rec.Session] == nil) {
			return errLimit
		}
		seen[rec.Key] = rec
		r[rec.Session] = append(r[rec.Session], rec)
	}
}
