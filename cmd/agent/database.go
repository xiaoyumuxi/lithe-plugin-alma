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

// Only these columns may be read, even through a view masquerading as a table.
static int listed(const char *const *names, const char *name) {
    for (; *names; names++) if (!strcmp(*names, name)) return 1;
    return 0;
}
static int access_check(void *unused, int op, const char *table, const char *column,
                        const char *db, const char *via) {
    static const char *const threads[] = {"id", "title", "metadata", "is_incognito", "created_at",
                                          "updated_at", "workspace_id", NULL};
    static const char *const messages[] = {"id", "thread_id", "message", "timestamp", "updated_at",
                                           "parent_tool_call_id", NULL};
    static const char *const workspaces[] = {"id", "path", "remote_host_id", NULL};
    if (via) return SQLITE_DENY;
    if (op == SQLITE_SELECT || op == SQLITE_FUNCTION) return SQLITE_OK;
    if (op != SQLITE_READ || !table || !column) return SQLITE_DENY;
    if (!strcmp(table, "chat_threads")) return listed(threads, column) ? SQLITE_OK : SQLITE_DENY;
    if (!strcmp(table, "chat_messages")) return listed(messages, column) ? SQLITE_OK : SQLITE_DENY;
    if (!strcmp(table, "workspaces")) return listed(workspaces, column) ? SQLITE_OK : SQLITE_DENY;
    return (!strcmp(table, "usage_records") || !strcmp(table, "aux_usage_records")) ? SQLITE_OK : SQLITE_DENY;
}
static int restrict_tables(sqlite3 *db) {
    return sqlite3_set_authorizer(db, access_check, NULL);
}
static int bind_text(sqlite3_stmt *stmt, const char *text, int size) {
    return sqlite3_bind_text(stmt, 1, text, size, SQLITE_TRANSIENT);
}
*/
import "C"

import (
	"context"
	"errors"
	"net/url"
	"os"
	"unsafe"
)

var errRead = errors.New("unreadable database")

// database is one read transaction over Alma's conversations.
type database struct {
	ctx    context.Context
	handle *C.sqlite3
}

func (d *database) prepare(query string) (*C.sqlite3_stmt, error) {
	text := C.CString(query)
	defer C.free(unsafe.Pointer(text))
	var stmt *C.sqlite3_stmt
	if C.sqlite3_prepare_v2(d.handle, text, -1, &stmt, nil) != C.SQLITE_OK {
		return nil, errRead
	}
	return stmt, nil
}

// row is the current row of a query.
type row struct{ stmt *C.sqlite3_stmt }

func (r row) text(column int) string { return string(r.bytes(column)) }

// bytes are valid until the next row.
func (r row) bytes(column int) []byte {
	text := C.sqlite3_column_text(r.stmt, C.int(column))
	if text == nil {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(text)), int(C.sqlite3_column_bytes(r.stmt, C.int(column))))
}

// count is false for what is no token count.
func (r row) count(column int) (int64, bool) {
	value := int64(C.sqlite3_column_int64(r.stmt, C.int(column)))
	kind := C.sqlite3_column_type(r.stmt, C.int(column))
	return value, (kind == C.SQLITE_INTEGER || kind == C.SQLITE_NULL) && value >= 0 && value <= 1<<50
}

func (d *database) each(query string, visit func(row)) error {
	stmt, err := d.prepare(query)
	if err != nil {
		return err
	}
	defer C.sqlite3_finalize(stmt)
	return d.step(stmt, visit)
}

func (d *database) step(stmt *C.sqlite3_stmt, visit func(row)) error {
	for {
		if err := d.ctx.Err(); err != nil {
			return err
		}
		switch C.sqlite3_step(stmt) {
		case C.SQLITE_DONE:
			return nil
		case C.SQLITE_ROW:
			visit(row{stmt})
		case C.SQLITE_INTERRUPT:
			if err := d.ctx.Err(); err != nil {
				return err
			}
			return errRead
		default:
			return errRead
		}
	}
}

// lookup answers a query with one text parameter, again and again.
type lookup struct {
	db   *database
	stmt *C.sqlite3_stmt
}

func (d *database) lookup(query string) (lookup, error) {
	stmt, err := d.prepare(query)
	return lookup{d, stmt}, err
}

func (l lookup) close() { C.sqlite3_finalize(l.stmt) }

func (l lookup) each(key string, visit func(row)) error {
	text := C.CString(key)
	defer C.free(unsafe.Pointer(text))
	C.sqlite3_reset(l.stmt)
	if C.bind_text(l.stmt, text, C.int(len(key))) != C.SQLITE_OK {
		return errRead
	}
	return l.db.step(l.stmt, visit)
}

// readDatabase runs work in one read transaction, so all it reads is of the same moment.
func readDatabase(ctx context.Context, path string, work func(db *database, hasAux bool) error) error {
	before, wal, err := inspect(path)
	if err != nil {
		return err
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
	db := &database{ctx: ctx}
	rc := C.open_readonly(file, &db.handle)
	if db.handle != nil {
		defer C.sqlite3_close(db.handle)
	}
	if rc != C.SQLITE_OK || C.sqlite3_busy_timeout(db.handle, 1000) != C.SQLITE_OK {
		return errRead
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		C.sqlite3_interrupt(db.handle)
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
		}
	}()
	// Closing the connection ends the transaction, even on cancellation.
	for _, sql := range []string{"PRAGMA temp_store=MEMORY", "PRAGMA query_only=ON", "PRAGMA trusted_schema=OFF", "BEGIN"} {
		if err := db.each(sql, func(row) {}); err != nil {
			return err
		}
	}
	hasAux := false
	if err := db.each(`SELECT 1 FROM sqlite_master WHERE type='table' AND name='aux_usage_records'`, func(row) { hasAux = true }); err != nil {
		return err
	}
	if C.restrict_tables(db.handle) != C.SQLITE_OK {
		return errRead
	}
	if err := work(db, hasAux); err != nil {
		return err
	}
	after, active, err := inspect(path)
	if err != nil || !os.SameFile(before, after) || wal != active ||
		(!wal && (before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()))) {
		return errRead
	}
	return ctx.Err()
}
