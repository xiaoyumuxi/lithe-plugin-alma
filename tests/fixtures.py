"""A synthetic Alma database. Tests never read a real one."""
import hashlib
import json
from pathlib import Path
import zipfile

DATABASE = 'Library/Application Support/alma/chat_threads.db'
PID = 'io.github.xiaoyumuxi.alma-agent'


def unpack(archive, root):
    with zipfile.ZipFile(archive) as z:
        assert sorted(z.namelist()) == ['bin/alma-agent', 'plugin.json']
        for info in z.infolist():
            path = Path(z.extract(info, root))
            path.chmod(info.external_attr >> 16 & 0o555)


def digest(root):
    return {p: (hashlib.sha256(p.read_bytes()).digest(), p.stat().st_mtime_ns)
            for p in root.rglob('*') if p.is_file()}


def at(second):
    return f'2025-03-01T00:00:{second:02}.000Z'


def say(db, chat, message, second, role, *parts, under=None):
    body = json.dumps(dict(id=message, role=role, parts=parts), ensure_ascii=False)
    db.execute('INSERT INTO chat_messages VALUES(?,?,?,?,?,?)', (message, chat, body, at(second), at(second), under))


def text(value):
    return dict(type='text', text=value)


def seed(db):
    db.executescript('''
        PRAGMA journal_mode=WAL;
        PRAGMA wal_autocheckpoint=0;
        CREATE TABLE workspaces(id TEXT PRIMARY KEY, path TEXT, remote_host_id TEXT);
        INSERT INTO workspaces VALUES('w', '/work/项目', NULL), ('far', '/srv', 'host');
        CREATE TABLE chat_threads(id TEXT PRIMARY KEY, title, metadata, is_incognito, created_at, updated_at, workspace_id);
        CREATE TABLE chat_messages(id TEXT PRIMARY KEY, thread_id, message, timestamp, updated_at, parent_tool_call_id);
        CREATE TABLE secrets(value);
        CREATE TABLE usage_records(id TEXT PRIMARY KEY, message_id, thread_id, timestamp, model, provider_id, input_tokens,
            output_tokens, cached_input_tokens, cache_write_input_tokens, reasoning_tokens);
        CREATE TABLE aux_usage_records(id TEXT PRIMARY KEY, purpose, thread_id, timestamp, model, provider_id, input_tokens,
            output_tokens, cached_input_tokens, cache_write_input_tokens, reasoning_tokens);
        PRAGMA wal_checkpoint(TRUNCATE);
    ''')
    for chat, title, metadata, incognito, workspace in [
            ('main', '主对话', dict(activePath=['q1', 'a1']), 0, 'w'),
            ('child', 'A subagent', dict(leadParentId='main'), 0, 'w'),
            ('branch', 'A branch', dict(branchOf='main'), 0, 'far'),
            ('HIDDEN1', 'HIDDEN', {}, 1, 'w'), ('HIDDEN2', 'HIDDEN', dict(isCron=True), 0, 'w'),
            ('HIDDEN3', '⏰ Cron: HIDDEN', {}, 0, 'w'), ('empty', 'HIDDEN', None, 0, None)]:
        db.execute('INSERT INTO chat_threads VALUES(?,?,?,?,?,?,?)',
                   (chat, title, metadata if metadata is None else json.dumps(metadata), incognito, at(0), at(30), workspace))
    db.execute("INSERT INTO chat_threads VALUES('bad', 'HIDDEN', '{', 0, ?, ?, NULL)", (at(0), at(1)))
    say(db, 'main', 'q1', 1, 'user', text('<system-reminder>HIDDEN</system-reminder>查一下日志'))
    say(db, 'main', 'a1', 2, 'assistant', dict(type='reasoning', text='HIDDEN'), text('Looking.'),
        dict(type='tool-Bash', toolCallId='t', state='output-available', input=dict(command='tail log'), output='HIDDEN'), text('Found it.'))
    say(db, 'main', 'old', 2, 'assistant', text('HIDDEN'))
    say(db, 'main', 'inner', 2, 'assistant', text('HIDDEN'), under='t')
    say(db, 'child', 'c1', 3, 'user', text('Read the log'))
    say(db, 'branch', 'b1', 4, 'user', text('Another way'))
    for chat in ['HIDDEN1', 'HIDDEN2', 'HIDDEN3', 'bad']:
        say(db, chat, chat, 5, 'user', text('HIDDEN'))
        use(db, 'u-' + chat, chat, chat, 5, 'x:HIDDEN', 1, 1)
    use(db, 'u1', 'a1', 'main', 3, 'magpie:lithe/gpt', 100, 20, 50, 20, 25)
    use(db, 'u2', 'c1', 'child', 4, 'magpie:lithe/gpt', 10, 5)
    db.execute("INSERT INTO aux_usage_records VALUES('u1','turn','main',?,'magpie:small','magpie',7,3,0,0,0)", (at(4),))
    db.commit()


def use(db, key, message, chat, second, model, *counts):
    counts = (counts + (0, 0, 0))[:5]
    db.execute('INSERT INTO usage_records VALUES(?,?,?,?,?,?,?,?,?,?,?)',
               (key, message, chat, at(second), model, model.split(':')[0], *counts))
