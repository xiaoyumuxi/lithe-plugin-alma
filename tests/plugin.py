"""Exercise the installed backend over the real SDK wire without a Core build."""
from contextlib import closing, contextmanager
import hashlib
import json
from pathlib import Path
import signal
import sqlite3
import subprocess
import sys
import tempfile

from fixtures import DATABASE, PID, digest, seed, unpack

BASE = dict(agentID='alma', sourceID='usage')


def timeout(*_):
    raise TimeoutError('SDK request timeout')


@contextmanager
def backend(root, home, locale='en-US'):
    p = subprocess.Popen([root / 'bin/alma-agent'], cwd=root, env={'HOME': str(home)},
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    serial = 0

    def send(frame):
        data = json.dumps(dict(jsonrpc='2.0', **frame)).encode()
        p.stdin.write(f'Content-Length: {len(data)}\r\n\r\n'.encode() + data)
        p.stdin.flush()

    def request(method, params):
        nonlocal serial
        serial += 1
        events = []
        signal.alarm(8)
        try:
            send(dict(id=serial, method=method, params=params))
            while True:
                header = p.stdout.readline()
                assert header.startswith(b'Content-Length: '), header
                size = int(header.split(b':')[1])
                assert size < (1 << 20) and p.stdout.readline() == b'\r\n', size
                reply = json.loads(p.stdout.read(size))
                if reply.get('method') == 'lithe/log':
                    events.append(reply['params'])
                    continue
                assert reply['id'] == serial, reply
                return reply, events
        finally:
            signal.alarm(0)

    def invoke(action, params, failure=None, **extra):
        name = 'alma.sessions.' + action
        reply, events = request('lithe/function/invoke', dict(functionID=name, operationID=f'op-{serial}',
                                                              params=params, **extra))
        assert 'PRIVATE' not in str(reply) and str(home) not in str(reply)
        if failure:
            assert 'result' not in reply and reply['error']['data']['code'] == failure, reply.keys()
            event, = events
            assert event['kind'] == 'operationFailed' and event['code'] == failure, event
            assert event['operationId'] == f'op-{serial-1}' and event['durationMs'] >= 0
            assert event['operation'] == name and 'PRIVATE' not in str(event) and str(home) not in str(event)
            return reply['error']['message']
        assert not events and 'result' in reply, (reply.get('error'), events)
        return reply['result']

    try:
        caps = {name: {'versions': [0]} for name in ['litheFunctions', 'litheLogging']}
        reply, events = request('initialize', dict(locale=locale, capabilities={'experimental': caps}))
        assert not events and reply['result']['serverInfo']['version'] == '0.0.1'
        negotiated = reply['result']['capabilities']['experimental']
        assert negotiated['litheLogging']['version'] == 0
        assert {f['id'] for f in negotiated['litheFunctions']['functions']} == {
            'alma.sessions.' + name for name in ['convert', 'scan', 'read']}
        yield invoke
        request('shutdown', {})
        send(dict(method='exit'))
        assert p.wait(timeout=4) == 0 and not p.stderr.read()
    finally:
        if p.poll() is None:
            p.kill()
            p.wait(timeout=3)
        for stream in [p.stdin, p.stdout, p.stderr]:
            stream.close()


def check_files(invoke, files):
    names = [f['name'] for f in files]
    assert names == sorted('alma-' + hashlib.sha256(b'thread\0' + t).hexdigest() + '.jsonl'
                           for t in [b'PRIVATE1', b'PRIVATE2'])
    calls = {}
    for f in files:
        assert set(f) == {'name', 'content'} and f['content'].endswith('\n') and '\r' not in f['content']
        head, body = f['content'].split('\n', 1)
        h, row = json.loads(head), json.loads(body)
        assert h['almaUsageV1'] == hashlib.sha256(body.encode()).hexdigest()
        assert h['sessionID'] == row['sessionID'] and f['name'] == 'alma-' + row['sessionID'] + '.jsonl'
        path = '/synthetic/cache/' + f['name']
        lines = [dict(offset=0, length=len(head)+1, text=head),
                 dict(offset=len(head)+1, length=len(body), text=body[:-1])]
        result = invoke('scan', dict(BASE, path=path, lines=lines))
        call, = result['calls']
        calls[call['model']] = call['tokens']
        item = dict(path=path, lines=[head])
        titles = invoke('read', dict(BASE, items=[item], mode='titles'))
        assert titles['items'] == [{'title': 'Alma · ' + h['sessionID'][:12]}]
        assert invoke('read', dict(BASE, items=[item], mode='messages')) == {'items': [{'messages': []}]}
    assert calls == {'m': dict(input=30, output=20, cacheRead=50, cacheWrite5m=20, reasoning=10),
                     'n': dict(input=10, output=4, cacheRead=2, cacheWrite5m=0, reasoning=1)}


def large_snapshot(invoke, db, params, home, after_first=None):
    request = params
    cursors, parts, sizes = set(), [], []
    name = 'alma-' + hashlib.sha256(b'thread\0PRIVATE1').hexdigest() + '.jsonl'
    for page in range(256):
        before = digest(home)
        reply = invoke('convert', request)
        assert digest(home) == before
        size = len(json.dumps(reply, separators=(',', ':')).encode())
        assert size < 1 << 20
        sizes.append(size)
        part, = reply['files']
        assert part['name'] == name and part['content'].endswith('\n') and '\r' not in part['content']
        parts.append(part['content'])
        if page:
            invoke('convert', request, 'alma.invalidCursor')  # replay, including the final page
        if 'nextCursor' not in reply:
            assert set(reply) == {'files'} and set(part) == {'name', 'content'}
            break
        assert set(reply) == {'files', 'nextCursor'}
        assert set(part) == {'name', 'content', 'more'} and part['more'] is True
        cursor = reply['nextCursor']
        assert cursor.isascii() and 0 < len(cursor) <= 128 and cursor not in cursors
        cursors.add(cursor)
        request = dict(BASE, paths=params['paths'], cursor=cursor)
        if not page:
            for bad in [dict(request, sourceID='other'), dict(request, agentID='other'),
                        dict(request, paths=['other']), dict(request, known={})]:
                invoke('convert', bad, 'alma.invalidSource')
            for bad in ['', None, '非', 'x'*129, '0'*64]:
                invoke('convert', dict(request, cursor=bad), 'alma.invalidCursor')
            invoke('convert', dict(request, paths=[]), 'alma.invalidCursor')
            if after_first:
                after_first(db)
    else:
        raise AssertionError('more than 256 pages')
    data = ''.join(parts).encode()
    assert 1 << 20 < len(data) <= 8 << 20 and len(parts) > 1
    head, body = data.split(b'\n', 1)
    assert json.loads(head)['almaUsageV1'] == hashlib.sha256(body).hexdigest()
    rows = [json.loads(line) for line in body.splitlines()]
    assert len(rows) == len({row['key'] for row in rows}) == 6000
    assert [row['key'] for row in rows] == sorted(row['key'] for row in rows)
    print('Single thread:', len(rows), 'rows,', len(data), 'bytes; page sizes:', sizes)
    return {name: hashlib.sha256(data).hexdigest()}, sum(row['tokens']['input'] for row in rows)


def verify(work, archive):
    root, home = work / 'installed', work / '隔离 HOME #?%'
    unpack(archive, root)
    before = digest(root)
    manifest = json.loads((root / 'plugin.json').read_bytes())
    assert manifest['id'] == PID and manifest['version'] == '0.0.1'
    agent, = manifest['agents']
    assert agent['id'] == 'alma' and agent['terminal'] == {'arguments': ['tui']}
    source, = agent['sessionSources']
    assert source == dict(id='usage', parserVersion=1, format='jsonLines',
                          roots=['${userHome}/Library/Application Support/alma'], include=['chat_threads.db'],
                          paged=True, convert='alma.sessions.convert', scan='alma.sessions.scan', read='alma.sessions.read')
    path = home / DATABASE
    path.parent.mkdir(parents=True)
    params = dict(BASE, paths=[str(path)], known={})
    with backend(root, home) as invoke:
        def convert(failure=None, known=None):
            start = digest(home)
            result = invoke('convert', dict(params, known=known or {}), failure)
            assert digest(home) == start, 'database, sidecar or HOME changed'
            if not failure:
                assert set(result) == {'files'}
                return result['files']

        assert invoke('convert', dict(BASE, paths=[], known={})) == {'files': []}
        convert('alma.invalidSource')
        with closing(sqlite3.connect(path, timeout=1)) as db:
            seed(db)
            assert Path(str(path) + '-wal').stat().st_size > 32
            files = convert()
            check_files(invoke, files)
            assert files == convert()
            invoke('convert', params, 'alma.invalidSource', caller={'pluginID': 'local.other'})
            known = {f['name']: hashlib.sha256(f['content'].encode()).hexdigest() for f in files}
            assert convert(known=known) == [dict(name=name, unchanged=True) for name in known]
            # A partial known set may not suppress the other file. A header
            # digest hashes only the body, not the entire UTF-8 content.
            first, second = files
            assert convert(known={first['name']: known[first['name']]}) == [
                dict(name=first['name'], unchanged=True), second]
            body_hash = json.loads(first['content'].split('\n', 1)[0])['almaUsageV1']
            assert convert(known={first['name']: body_hash}) == files
            for bad in [dict(BASE, paths=[]), dict(params, known=None), dict(params, known=[]),
                        dict(params, known={'old.jsonl': 'A'*64}), dict(params, known={'old.jsonl': 'bad'}),
                        dict(params, agentID='other'), dict(params, sourceID='other'),
                        dict(params, paths=[DATABASE]), dict(params, paths=[str(path), str(path)]),
                        dict(params, paths=[str(path.parent) + '/./chat_threads.db']),
                        dict(params, paths=[str(path) + '-wal']), dict(params, extra=True)]:
                assert 'default Alma' in invoke('convert', bad, 'alma.invalidSource')
            db.execute("INSERT INTO usage_records SELECT id,thread_id,timestamp,model,provider_id,101,20,50,20,10 "
                       "FROM usage_records WHERE thread_id='PRIVATE1' LIMIT 1")
            db.commit()
            convert('alma.invalidUsage')
            db.execute('DELETE FROM usage_records WHERE input_tokens=101')
            db.commit()
            assert convert() == files
            db.execute("UPDATE usage_records SET input_tokens=110 WHERE thread_id='PRIVATE1'")
            assert convert() == files, 'read uncommitted rows'
            db.commit()
            changed = convert()
            assert len(changed) == 2 and sum(a != b for a, b in zip(files, changed)) == 1
            assert convert(known=known) == [b if a != b else dict(name=b['name'], unchanged=True)
                                            for a, b in zip(files, changed)]
            db.execute("UPDATE chat_threads SET is_incognito=1 WHERE id='PRIVATE2'")
            db.commit()
            assert convert(known=known) == [f for f in changed if f not in files]
            db.execute('DELETE FROM usage_records')
            db.execute('DROP TABLE aux_usage_records')
            db.commit()
            assert convert(known=known) == []
            db.executemany('INSERT INTO usage_records VALUES(?, ?, ?, ?, NULL,10,1,0,0,0)',
                           [(str(i), 'PRIVATE1', '2025-03-02T00:00:00Z', 'm') for i in range(6000)])
            db.commit()

            def correct_middle(writer):
                middle = sorted(range(6000), key=lambda i: hashlib.sha256(b'usage_records\0' + str(i).encode()).digest())[3000]
                writer.execute('UPDATE usage_records SET input_tokens=11 WHERE id=?', (str(middle),))
                writer.commit()

            old, total = large_snapshot(invoke, db, params, home, correct_middle)
            assert total == 60000, 'a continuation observed a later WAL commit'
            current, total = large_snapshot(invoke, db, dict(params, known=old), home)
            assert total == 60001 and current != old
            for _ in range(2):
                reused = convert(known=current)
                assert reused == [dict(name=next(iter(current)), unchanged=True)]
            print('Repeated refresh: one unchanged file,', len(json.dumps({'files': reused}, separators=(',', ':'))), 'bytes')
            db.execute('DELETE FROM usage_records')
            db.commit()
            assert convert(known=current) == []
            db.executemany('INSERT INTO usage_records VALUES(?, ?, ?, ?, NULL,10,1,0,0,0)',
                           ((str(i), 'PRIVATE1', '2025-03-02T00:00:00Z', 'm'*120) for i in range(24000)))
            db.commit()
            convert('alma.snapshotLimit', known=current)
            db.execute('UPDATE usage_records SET input_tokens=-1')
            db.commit()
            convert('alma.invalidUsage')
            db.execute('DELETE FROM usage_records')
            db.commit()
            # A provider may report reasoning above output; keep it within output
            # instead of failing the whole snapshot.
            db.execute("INSERT INTO usage_records VALUES('clamp','PRIVATE1','2025-03-02T00:00:00Z','m',NULL,10,5,0,0,9)")
            db.commit()
            clamped, = convert()
            row, = [json.loads(line) for line in clamped['content'].splitlines()[1:]]
            assert row['tokens'] == dict(input=10, output=5, cacheRead=0, cacheWrite5m=0, reasoning=5), row
            db.execute('DELETE FROM usage_records')
            db.commit()
            assert db.execute('PRAGMA wal_checkpoint(TRUNCATE)').fetchone() == (0, 0, 0)
        # Apple SQLite may retain an empty WAL and index after close.
        for suffix in ['-wal', '-shm']:
            Path(str(path) + suffix).unlink(missing_ok=True)
        assert convert() == []  # closed WAL DB: no new sidecars
        with closing(sqlite3.connect(path, timeout=1)) as db:
            db.executescript('''PRAGMA journal_mode=DELETE;
                ALTER TABLE usage_records RENAME TO messages;
                CREATE VIEW usage_records AS SELECT * FROM messages;''')
        convert('alma.databaseRead')
        invoke('scan', dict(BASE, path='invalid', lines=[]), 'alma.invalidExport')
        invoke('read', dict(BASE, mode='titles', items=[dict(lines=[])]), 'alma.invalidExport')
    with backend(root, home, 'zh-Hans') as invoke:
        assert '来源' in invoke('convert', dict(BASE, paths=['bad'], known={}), 'alma.invalidSource')
        assert '游标' in invoke('convert', dict(BASE, paths=[str(path)], cursor='0'*64), 'alma.invalidCursor')
    assert digest(root) == before and not (home / '.lithe-alma-usage').exists()
    print('SDK ZIP: convert/scan/read, committed WAL, privacy, limits, logs and read-only checks passed')


if __name__ == '__main__':
    signal.signal(signal.SIGALRM, timeout)
    with tempfile.TemporaryDirectory() as tmp:
        verify(Path(tmp).resolve(), Path(sys.argv[1]).resolve())
