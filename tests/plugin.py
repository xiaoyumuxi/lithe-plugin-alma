"""Run the packaged backend as Lithe and Lithe Agent Manager do, over a synthetic database."""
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

SOURCES = [f'chats-{i}' for i in range(1, 5)]
POINT = 'lithe.agentAdapter'
TOOL = PID + ':alma'


def timeout(*_):
    raise TimeoutError('request timeout')


class Backend:
    def __init__(self, root, home, locale):
        self.p = subprocess.Popen([root / 'bin/alma-agent'], cwd=root, env={'HOME': str(home)},
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.serial, self.logs, self.missing, self.home = 0, [], False, str(home)
        offer = {name: {'versions': [0]} for name in ['litheFunctions', 'litheLogging']}
        reply = self.request(None, 'initialize', dict(locale=locale, capabilities={'experimental': offer}))
        self.version = reply['result']['serverInfo']['version']
        self.send(dict(method='initialized', params={}))

    def send(self, message):
        data = json.dumps(dict(jsonrpc='2.0', **message)).encode()
        self.p.stdin.write(f'Content-Length: {len(data)}\r\n\r\n'.encode() + data)
        self.p.stdin.flush()

    def receive(self):
        head = self.p.stdout.readline()
        assert head.startswith(b'Content-Length: '), head
        assert self.p.stdout.readline() == b'\r\n'
        return json.loads(self.p.stdout.read(int(head.split(b':')[1])))

    def open(self, channel):
        self.send(dict(method='lithe/host/channels/didOpen',
                       params=dict(channelID=channel, pluginID='dev.lithe.agent-manager', point=POINT, version=1)))
        # Lithe Agent Manager offers functions only: no logging and no language.
        reply = self.request(channel, 'initialize', dict(capabilities={'experimental': {'litheFunctions': {'versions': [0]}}}))
        functions = {f['id'] for f in reply['result']['capabilities']['experimental']['litheFunctions']['functions']}
        assert functions == {'alma.sessions.convert', 'alma.sessions.scan', 'alma.sessions.read', 'agentAdapter.resolveTool'}
        self.on(channel, dict(method='initialized', params={}))

    def on(self, channel, message):
        self.send(dict(method='lithe/host/channels/didReceive',
                       params=dict(channelID=channel, text=json.dumps(dict(jsonrpc='2.0', **message)))))

    def request(self, channel, method, params):
        self.serial += 1
        serial, message = self.serial, dict(id=self.serial, method=method, params=params)
        signal.alarm(20)
        try:
            self.on(channel, message) if channel else self.send(message)
            while True:
                got = self.receive()
                if got.get('method') == 'lithe/log':
                    self.logs.append(got['params'])
                elif got.get('method') == 'lithe/host/channels/send':
                    self.send(dict(id=got['id'], result=None))
                    inner = json.loads(got['params']['text'])
                    assert got['params']['channelID'] == channel and inner['id'] == serial, inner
                    return inner
                elif got.get('method') == 'lithe/host/tools/resolve':
                    assert got['params'] == dict(tool=TOOL, context=dict(contextID='w', generation=2)), got
                    if self.missing:
                        self.send(dict(id=got['id'], error=dict(code=-32025, message='Not installed', data=dict(details=dict(reason='notFound')))))
                    else:
                        self.send(dict(id=got['id'], result=dict(executable='/bin/alma', version='1.2', environment={'A': 'b'})))
                elif 'method' in got:
                    self.send(dict(id=got['id'], result=None))
                elif got['id'] == serial:
                    return got
        finally:
            signal.alarm(0)

    def call(self, function, params, failure=None):
        self.logs.clear()
        reply = self.request('a', 'lithe/function/invoke', dict(functionID=function, operationID='op', params=params))
        assert 'HIDDEN' not in json.dumps([reply, self.logs])
        if failure:
            assert reply['error']['data']['code'] == failure, reply
            assert self.home not in json.dumps([reply, self.logs], ensure_ascii=False)
            event, = self.logs
            assert event['kind'] == 'operationFailed' and event['code'] == failure and event['operation'] == function, event
            return reply['error']['message']
        assert 'result' in reply, reply
        return reply['result']

    def session(self, action, source, failure=None, **params):
        return self.call('alma.sessions.' + action, dict(agentID='alma', sourceID=source, **params), failure)


@contextmanager
def backend(root, home, locale='en-US'):
    b = Backend(root, home, locale)
    try:
        b.open('a')
        yield b
        b.send(dict(method='lithe/host/channels/didClose', params=dict(channelID='a', code='plugin.channel.closed', message='')))
        b.request(None, 'shutdown', {})
        b.send(dict(method='exit'))
        assert b.p.wait(timeout=4) == 0 and not b.p.stderr.read()
    finally:
        if b.p.poll() is None:
            b.p.kill()
            b.p.wait(timeout=3)
        for stream in [b.p.stdin, b.p.stdout, b.p.stderr]:
            stream.close()


def convert(b, home, known=None):
    """All files of all sources by name, None for one that did not change."""
    before, files = digest(home), {}
    for source in SOURCES:
        params = dict(known=known or {})
        while True:
            page = b.session('convert', source, paths=[str(home / DATABASE)], **params)
            for f in page['files']:
                files[f['name']] = None if f.get('unchanged') else (files.get(f['name']) or '') + f['content']
            if 'nextCursor' not in page:
                break
            params = dict(cursor=page['nextCursor'])
    assert digest(home) == before, 'the database, a file next to it or HOME changed'
    return files


def filename(chat):
    return 'alma-' + hashlib.sha256(chat.encode()).hexdigest() + '.jsonl'


def scan(b, chat, content):
    lines, offset = [], 0
    for text in content.splitlines(keepends=True):
        length = len(text.encode())
        lines.append(dict(offset=offset, length=length, text=text[:-1]))
        offset += length
    path = '/cache/' + filename(chat)
    whole = b.session('scan', 'chats-1', path=path, lines=lines, threads=True, promptRanges=True)
    # However the lines are split, the records are the same.
    parts, state = {k: [] for k in ['sessions', 'calls', 'spans', 'threads']}, None
    for line in lines:
        part = b.session('scan', 'chats-1', path=path, lines=[line], threads=True, promptRanges=True, **(dict(state=state) if state else {}))
        state = part['state']
        for k, v in parts.items():
            v += part[k]
    assert parts == {k: whole[k] for k in parts}

    def read(mode, **more):
        item, = b.session('read', 'chats-1', mode=mode, items=[dict(path=path, lines=[line['text'] for line in lines])], **more)['items']
        return item

    return whole, read


def check_records(b, files):
    assert set(files) == {filename(c) for c in ['main', 'child', 'branch']}
    whole, read = scan(b, 'main', files[filename('main')])
    session, = whole['sessions']
    assert session['sessionID'] == 'main' and session['cwd'] == '/work/项目' and 'parentSessionID' not in session
    assert session['updatedAtMs'] - session['startedAtMs'] == 30000 and not whole['threads']
    assert [s['text'] for s in whole['spans']] == ['查一下日志', 'Looking.', 'Found it.']
    first, second = whole['calls']
    assert first['tokens'] == dict(input=30, output=20, cacheRead=50, cacheWrite5m=20, reasoning=20), first
    assert (first['model'], first['provider'], first['purpose']) == ('lithe/gpt', 'magpie', 'main')
    assert (second['model'], second['purpose']) == ('small', 'turn') and first['key'] != second['key']
    assert first['promptRange'] == whole['spans'][0]['range']
    assert read('titles') == {'title': '主对话'}
    plain = read('messages')['messages']
    assert [(m['role'], m['text']) for m in plain] == [
        ('user', '查一下日志'), ('assistant', 'Looking.'), ('tool', 'tail log'), ('assistant', 'Found it.')]
    assert all('id' not in m and 'toolCallID' not in m for m in plain)
    tool = read('messages', messageIDs=True, toolCalls=True)['messages'][2]
    assert tool['id'] and tool['toolCallID'] and (tool['status'], tool['toolKind'], tool['title']) == ('completed', 'execute', 'tail log')

    whole, _ = scan(b, 'child', files[filename('child')])
    thread, = whole['threads']
    assert not whole['sessions'] and (thread['sessionID'], thread['threadID']) == ('main', 'child') and 'parentThreadID' not in thread
    assert (whole['calls'][0]['sessionID'], whole['calls'][0]['threadID']) == ('main', 'child')
    whole, _ = scan(b, 'branch', files[filename('branch')])
    session, = whole['sessions']
    assert session['parentSessionID'] == 'main' and 'cwd' not in session


def check_manifest(manifest):
    assert manifest['id'] == PID and 'agents' not in manifest and manifest['permissions'] == ['backend.launch']
    extension, = manifest['pluginExtensions']['extensions']
    data = extension['data']
    assert (extension['point'], extension['version'], data['version']) == (POINT, 1, manifest['version'])
    assert len(json.dumps(data).encode()) <= 16 << 10
    agent, = data['agents']
    assert agent['id'] == 'alma' and agent['tool'] == TOOL and manifest['requiresTools'] == [TOOL]
    assert [s['id'] for s in agent['sessionSources']] == SOURCES and all(s['paged'] for s in agent['sessionSources'])


def verify(work, archive):
    root, home = work / 'installed', work / '隔离 HOME #?%'
    unpack(archive, root)
    before = digest(root)
    manifest = json.loads((root / 'plugin.json').read_bytes())
    check_manifest(manifest)
    path = home / DATABASE
    path.parent.mkdir(parents=True)
    with backend(root, home) as b:
        assert b.version == manifest['version']
        tool = dict(tool=TOOL, context=dict(contextID='w', generation=2))
        assert b.call('agentAdapter.resolveTool', tool) == dict(executable='/bin/alma', version='1.2', environment={'A': 'b'})
        b.missing = True
        assert b.call('agentAdapter.resolveTool', tool, 'tool.notFound') == 'Not installed'

        assert b.session('convert', 'chats-1', paths=[], known={}) == {'files': []}
        assert 'default Alma' in b.session('convert', 'chats-1', 'alma.invalidSource', paths=[str(path)], known={})
        with closing(sqlite3.connect(path, timeout=1)) as db:
            seed(db)
            assert Path(str(path) + '-wal').stat().st_size > 32
            files = convert(b, home)
            check_records(b, files)
            known = {name: hashlib.sha256(content.encode()).hexdigest() for name, content in files.items()}
            assert convert(b, home, known) == dict.fromkeys(files)

            # Uncommitted changes do not show, committed ones only touch their conversation.
            db.execute("UPDATE chat_messages SET message=replace(message, 'Found it.', 'Fixed it.'), updated_at='later' WHERE id='a1'")
            assert convert(b, home, known) == dict.fromkeys(files)
            db.commit()
            changed = {name: content for name, content in convert(b, home, known).items() if content}
            assert list(changed) == [filename('main')] and 'Fixed it.' in changed[filename('main')]

            # A record that makes no sense is left out and logged, and stops nothing else.
            db.execute("UPDATE usage_records SET input_tokens=-1 WHERE id='u2'")
            db.commit()
            b.logs.clear()
            reply = b.request('a', 'lithe/function/invoke', dict(functionID='alma.sessions.convert', operationID='op', params=dict(
                agentID='alma', sourceID='chats-1', paths=[str(path)], known={})))
            assert 'result' in reply and [(e['kind'], e['code'], e['count']) for e in b.logs] == [('degraded', 'alma.invalidUsage', 1)], b.logs

            db.execute("UPDATE chat_threads SET is_incognito=1 WHERE id IN ('main', 'child')")
            db.commit()
            assert set(convert(b, home)) == {filename('branch')}
            assert db.execute('PRAGMA wal_checkpoint(TRUNCATE)').fetchone() == (0, 0, 0)
        # Apple SQLite may retain an empty WAL and index after close.
        for suffix in ['-wal', '-shm']:
            Path(str(path) + suffix).unlink(missing_ok=True)
        assert set(convert(b, home)) == {filename('branch')}  # a closed database: no new files next to it
        with closing(sqlite3.connect(path, timeout=1)) as db:
            db.executescript('''PRAGMA journal_mode=DELETE;
                ALTER TABLE usage_records RENAME TO other;
                CREATE VIEW usage_records AS SELECT * FROM other;''')
        b.session('convert', 'chats-1', 'alma.databaseRead', paths=[str(path)], known={})
        b.session('scan', 'chats-1', 'alma.invalidExport', path='x', lines=[dict(offset=0, length=3, text='{}')])
        b.session('read', 'other', 'alma.invalidExport', mode='titles', items=[])
    with backend(root, home, 'zh-Hans') as b:
        assert '来源' in b.session('convert', 'chats-1', 'alma.invalidSource', paths=['bad'], known={})
        assert '游标' in b.session('convert', 'chats-1', 'alma.invalidCursor', paths=[str(path)], cursor='0' * 64)
    assert digest(root) == before
    print('Package: channel, tool, conversations, subagents, branches, usage, privacy, logs and read-only checks passed')


if __name__ == '__main__':
    signal.signal(signal.SIGALRM, timeout)
    with tempfile.TemporaryDirectory() as tmp:
        verify(Path(tmp).resolve(), Path(sys.argv[1]).resolve())
