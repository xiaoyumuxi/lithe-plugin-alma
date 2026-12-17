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
                assert size < (2 << 20) and p.stdout.readline() == b'\r\n'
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
        assert not events and reply['result']['serverInfo']['version'] == '0.2.0'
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


def verify(work, archive):
    root, home = work / 'installed', work / '隔离 HOME #?%'
    unpack(archive, root)
    before = digest(root)
    manifest = json.loads((root / 'plugin.json').read_bytes())
    assert manifest['id'] == PID and manifest['version'] == '0.2.0'
    agent, = manifest['agents']
    assert agent['id'] == 'alma' and agent['terminal'] == {'arguments': ['tui']}
    source, = agent['sessionSources']
    assert source == dict(id='usage', parserVersion=1, format='jsonLines',
                          roots=['${userHome}/Library/Application Support/alma'], include=['chat_threads.db'],
                          convert='alma.sessions.convert', scan='alma.sessions.scan', read='alma.sessions.read')
    path = home / DATABASE
    path.parent.mkdir(parents=True)
    params = dict(BASE, paths=[str(path)])
    with backend(root, home) as invoke:
        def convert(failure=None):
            start = digest(home)
            result = invoke('convert', params, failure)
            assert digest(home) == start, 'database, sidecar or HOME changed'
            if not failure:
                assert set(result) == {'files'}
                return result['files']

        assert invoke('convert', dict(BASE, paths=[])) == {'files': []}
        convert('alma.invalidSource')
        with closing(sqlite3.connect(path, timeout=1)) as db:
            seed(db)
            assert Path(str(path) + '-wal').stat().st_size > 32
            files = convert()
            check_files(invoke, files)
            assert files == convert()
            invoke('convert', params, 'alma.invalidSource', caller={'pluginID': 'local.other'})
            for bad in [dict(params, agentID='other'), dict(params, sourceID='other'),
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
            db.execute("UPDATE chat_threads SET is_incognito=1 WHERE id='PRIVATE2'")
            db.commit()
            assert len(convert()) == 1
            db.execute('DELETE FROM usage_records')
            db.execute('DROP TABLE aux_usage_records')
            db.commit()
            assert convert() == []
            db.executemany('INSERT INTO usage_records VALUES(?, ?, ?, ?, NULL,10,1,0,0,0)',
                           [(str(i), 'PRIVATE1', '2025-03-02T00:00:00Z', 'm') for i in range(2500)])
            db.commit()
            large, = convert()
            assert len(large['content']) > 512 * 1024 and large['content'].count('\n') == 2501
            db.execute('INSERT INTO usage_records SELECT id || "x", thread_id, timestamp, model, NULL,10,1,0,0,0 FROM usage_records')
            db.commit()
            convert('alma.snapshotLimit')
            db.execute('UPDATE usage_records SET input_tokens=-1')
            db.commit()
            convert('alma.invalidUsage')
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
        assert '来源' in invoke('convert', dict(BASE, paths=['bad']), 'alma.invalidSource')
    assert digest(root) == before and not (home / '.lithe-alma-usage').exists()
    print('SDK ZIP: convert/scan/read, committed WAL, privacy, limits, logs and read-only checks passed')


if __name__ == '__main__':
    signal.signal(signal.SIGALRM, timeout)
    with tempfile.TemporaryDirectory() as tmp:
        verify(Path(tmp).resolve(), Path(sys.argv[1]).resolve())
