"""Use only generated SQLite data and a synthetic HOME, including in child processes."""
from contextlib import closing, contextmanager
import argparse
import hashlib
import json
import os
from pathlib import Path
import signal
import sqlite3
import subprocess
import sys
import time
import tempfile

import jsonschema

from fixtures import DATABASE, KEY, PID, TARGET, digest, seed, unpack

ROOT = Path(__file__).resolve().parents[1]


def sha256(path):
    h = hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def timeout(*_):
    raise TimeoutError('Core request timeout')


@contextmanager
def runtime(work, home, args):
    # The caller owns the local Core build. Only link this tiny C driver.
    flags = ['-liconv', '-framework', 'CoreFoundation']
    if args.native_libs:
        flags = [flag for flag in args.native_libs.read_text().split() if flag not in ('-lSystem', '-lc', '-lm')]
    bridge = work / 'core'
    subprocess.run(['clang', '-mmacosx-version-min=13.0', '-I', args.include, ROOT / 'tests/core.c',
                    args.core_lib, *flags, '-o', bridge], check=True, timeout=60)
    p = subprocess.Popen([bridge], cwd=work, env={'HOME': str(home), 'TMPDIR': str(work)}, start_new_session=True,
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE)

    def execute(cmd, denied=False, **args):
        signal.alarm(10)
        try:
            p.stdin.write(json.dumps(dict(command=cmd, payload=args)).encode() + b'\n')
            p.stdin.flush()
            answer = json.loads(p.stdout.readline())
        finally:
            signal.alarm(0)
        if denied is None:
            return answer
        assert answer['ok'] != denied, (cmd, answer)
        return answer['error'] if denied else answer['data']

    try:
        yield execute
        p.stdin.close()
        assert p.wait(timeout=4) == 0
    finally:
        if p.poll() is None:
            os.killpg(p.pid, signal.SIGKILL)
            p.wait(timeout=3)
        p.stdin.close()
        p.stdout.close()


def install(core, root, schema):
    manifest = json.loads((root / 'plugin.json').read_text())
    jsonschema.Draft202012Validator(json.loads(schema.read_bytes())).validate(manifest)
    source, = manifest['agents'][0]['sessionSources']
    assert source['paged'] is True and source['convert'] == 'alma.sessions.convert'
    caps = {name: [0] for name in ['agents', 'backend', 'toolDefinitions']}
    review = core('plugins.marketplace.installReview', manifest=manifest, hostCapabilities=caps,
                  expectedID=PID, expectedVersion='0.0.1')
    assert review['status'] == 'ok', review
    facts = review['review']
    assert set(facts['permissions']) == {'agents.run', 'agents.sessions.read', 'backend.launch'}
    print('Review:', facts['programs'], facts['permissions'])
    assert 'bin/alma-agent' in json.dumps(facts['programs'])
    assert core('plugins.marketplace.installReview', manifest=dict(manifest, permissions=['backend.launch']))['status'] == 'rejected'
    assert core('plugins.declarative.validate', manifest=manifest, hostCapabilities=caps)['status'] == 'ok'
    registry = {'plugins': [{'manifest': manifest}]}
    tool = PID + ':alma'
    entry, = core('toolchains.registry', **registry)['registry']['definitions']
    assert entry['definition']['id'] == tool
    probe = core('toolchains.checkVersion', registry=registry, tool=tool, output='alma 1.2.3')
    assert probe['version'] == {'version': '1.2.3', 'satisfied': True}, probe
    executable = '/synthetic/bin/alma'
    launch = core('toolchains.instantiateLaunch', registry=registry, tool=tool, executable=executable,
                  arguments=manifest['agents'][0]['terminal']['arguments'])
    assert launch['launch']['executable'] == executable and launch['launch']['arguments'] == ['tui'], launch
    print('Toolchain:', launch['launch'])
    return manifest


def configure(core, manifest, enable):
    grants = [x for x in manifest['permissions'] if enable or x != 'agents.sessions.read']
    result = core('agents.configure', plugins=[dict(manifest=manifest, grantedPermissions=grants)])
    assert not result['rejected'], result
    agent, = core('agents.catalog')['agents']
    assert agent['terminalArguments'] == ['tui'] and agent['forms'] == ['terminal'] and agent['mayRun'], agent
    assert agent['tool'] == PID + ':alma' and agent['mayReadSessions'] == enable


@contextmanager
def backend(core, root, home):
    reply = core('lsp.startServer', pluginId=PID, role='backend', providerId=PID,
                 executablePath=str(root / 'bin/alma-agent'), environment={'HOME': str(home)},
                 workingDirectory=str(root), rootUri=home.as_uri(), locale='zh-Hans', initializeTimeoutMilliseconds=5000)
    session = reply['sessionId']
    try:
        assert reply['channel'] == 'plugins/' + PID + '/host', reply
        deadline = time.monotonic() + 6
        while time.monotonic() < deadline:
            events = core('lsp.waitEvents', sessionId=session, timeoutMilliseconds=500)['events']
            if 'alma.sessions.convert' in json.dumps(events):
                break
        else:
            raise TimeoutError('SDK did not register')
        yield session
    finally:
        core('lsp.stopServer', sessionId=session)


def verify(work, args):
    home, root = work / 'fake-home', work / 'installed'
    unpack(args.plugin, root)
    before = digest(root)
    database = home / DATABASE
    database.parent.mkdir(parents=True)
    with closing(sqlite3.connect(database, timeout=1)) as db, runtime(work, home, args) as core:
        seed(db)
        assert Path(str(database) + '-wal').stat().st_size > 32
        manifest = install(core, root, args.contract / 'plugin-manifest.schema.json')
        configure(core, manifest, False)
        core('agentSessions.configure', cacheDirectory=str(work / 'cache'), userHome=str(home))
        error = core('agentSessions.sync', denied=True, **TARGET)
        assert error.get('details') == 'agentSessions.readNotGranted', error
        configure(core, manifest, True)

        def stats(group='all'):
            return core('agentSessions.stats', agents=[KEY], groupBy=group, utcOffsetSeconds=0)['summaries']

        def check(expected, calls, files):
            original = digest(home)
            result = core('agentSessions.sync', **TARGET)
            assert digest(home) == original, 'sync modified the source or HOME'
            assert result['filesFailed'] == 0 and result['filesRead'] == files, result
            rows = stats()
            if not calls:
                assert not rows, rows
                print('Core stats: empty')
                return
            row, = rows
            assert row['calls'] == calls and row['tokens'] == dict(zip(
                ['input', 'output', 'cacheRead', 'cacheWrite5m', 'cacheWrite1h', 'reasoning'], expected)), row
            print('Core stats:', calls, row['tokens'])

        with backend(core, root, home):
            check([40, 24, 52, 20, 0, 11], 2, 2)
            check([40, 24, 52, 20, 0, 11], 2, 0)
            assert {r['key']['model']: r['calls'] for r in stats('model')} == {'m': 1, 'n': 1}
            assert stats('agent')[0]['key']['agent'] == KEY
            assert len(stats('session')) == 2
            assert stats('day')[0]['key']['date'] == '2025-03-01'
            assert stats()[0]['firstStartedAtMs'] == 1740787200000
            assert stats()[0]['lastStartedAtMs'] == 1740787200123
            sessions = core('agentSessions.list', titles=True)['sessions']
            assert len(sessions) == 2 and all(s['title'].startswith('Alma · ') for s in sessions), sessions
            assert 'PRIVATE' not in str(sessions)
            for session in sessions:
                assert Path(session['path']).name == 'alma-' + session['sessionID'] + '.jsonl'
                result = core('agentSessions.read', agent=KEY, path=session['path'],
                              range={'start': 0, 'end': session['readBytes']})
                assert not result['messages'] and not result['changed'], result
            # WAL-only changes must invalidate the snapshot even when the main file does not change.
            main = sha256(database)
            db.execute("UPDATE usage_records SET input_tokens=110 WHERE thread_id='PRIVATE1'")
            db.commit()
            assert sha256(database) == main
            check([50, 24, 52, 20, 0, 11], 2, 1)
            db.execute("UPDATE chat_threads SET is_incognito=1 WHERE id='PRIVATE2'")
            db.commit()
            check([40, 20, 50, 20, 0, 10], 1, 0)
            db.execute('DELETE FROM usage_records')
            db.commit()
            check([], 0, 0)
            assert not core('agentSessions.list', titles=True)['sessions']
            # One session larger than a convert response, even before JSON escaping.
            db.executemany('INSERT INTO usage_records VALUES(?, ?, ?, ?, NULL,10,1,0,0,0)',
                           [(str(i), 'PRIVATE1', '2025-03-02T00:00:00Z', 'm') for i in range(6000)])
            db.commit()
            check([60000, 6000, 0, 0, 0, 0], 6000, 1)
            session, = core('agentSessions.list', titles=True)['sessions']
            assert session['readBytes'] > 1 << 20, session['readBytes']
            check([60000, 6000, 0, 0, 0, 0], 6000, 0)
            middle = sorted(range(6000), key=lambda i: hashlib.sha256(b'usage_records\0' + str(i).encode()).digest())[3000]
            db.execute('UPDATE usage_records SET input_tokens=11 WHERE id=?', (str(middle),))
            db.commit()
            check([60001, 6000, 0, 0, 0, 0], 6000, 1)
            check([60001, 6000, 0, 0, 0, 0], 6000, 0)
            db.execute('DELETE FROM usage_records WHERE id=?', (str(middle),))
            db.commit()
            check([59990, 5999, 0, 0, 0, 0], 5999, 1)
            events = core('diagnostics.drainCoreEvents')['events']
            assert not [e for e in events if e['event'].startswith('plugins.operation.')], events
            # Two identical failed syncs must each make exactly one conversion attempt.
            db.execute('UPDATE usage_records SET input_tokens=-1')
            db.commit()
            previous = stats()
            for _ in range(2):
                original = digest(home)
                failed = core('agentSessions.sync', denied=None, **TARGET)
                assert not failed['ok'] or failed['data']['filesFailed'] == 1, failed
                assert digest(home) == original and stats() == previous
                logs = core('diagnostics.drainCoreEvents')['events']
                assert 'PRIVATE' not in str(logs) and str(home) not in str(logs)
                failure, = [e for e in logs if e['event'].startswith('plugins.operation.')]
                assert failure['event'] == 'plugins.operation.failed' and failure['channel'] == 'plugins/' + PID + '/host'
                assert failure['level'] == 'ERROR' and failure.get('op'), failure
                assert failure['fields']['operation'] == 'alma.sessions.convert'
                assert failure['fields']['code'] == 'alma.invalidUsage'
            db.execute('DELETE FROM usage_records')
            db.commit()
            check([], 0, 0)
            assert not core('agentSessions.list', titles=True)['sessions']
            check([], 0, 0)
    assert before == digest(root) and not (home / '.lithe-alma-usage').exists()
    print('Installed package unchanged; Core sync passed')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Test a prebuilt local Core against the 0.0.1 plugin ZIP')
    parser.add_argument('--core-lib', type=Path, required=True, help='liblithe_core.a')
    parser.add_argument('--contract', type=Path, required=True, help='local shared/plugins/contract/v1 directory')
    parser.add_argument('--include', type=Path, help='directory containing lithe_core.h')
    parser.add_argument('--native-libs', type=Path, help='optional native-static-libs.txt')
    parser.add_argument('--plugin', type=Path, default=ROOT.parent / 'alma-agent-0.0.1-darwin-arm64.zip')
    args = parser.parse_args()
    args.contract = args.contract.resolve(strict=True)
    if args.include is None:
        args.include = args.contract.parents[3] / 'rust/crates/core/include'
    signal.signal(signal.SIGALRM, timeout)
    for path in [args.core_lib, args.include / 'lithe_core.h', args.contract / 'plugin-manifest.schema.json', args.plugin]:
        print(path.name, sha256(path))
    with tempfile.TemporaryDirectory() as tmp:
        verify(Path(tmp).resolve(), args)
