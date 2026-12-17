"""Offline macOS plugin build using the locked SDK, independent of the test Core."""
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parent
CORE = Path(os.environ.get('LITHE_CORE_RUST_DIR', ROOT.parent / 'core')).resolve()
LOCK = json.loads((ROOT / 'core.lock.json').read_text())
REV = LOCK['commit']
SDK = 'shared/plugins/sdk/go'
VERSION = json.loads((ROOT / 'plugin.json').read_text())['version']
BASENAME = f'alma-agent-{VERSION}-darwin-arm64'
PLUGIN = BASENAME + '.zip'


def git(*args):
    return subprocess.check_output(['git', '-C', CORE, *args], timeout=15)


def pack(target, entries):
    with zipfile.ZipFile(target, 'w', zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for name, source, mode in entries:
            info = zipfile.ZipInfo(name)
            info.external_attr = (0o100000 | mode) << 16
            archive.writestr(info, source.read_bytes(), zipfile.ZIP_DEFLATED)


def build(work, check):
    if (platform.system(), platform.machine()) != ('Darwin', 'arm64'):
        raise SystemExit('Requires macOS arm64 / 需要 macOS arm64')
    for key, ref in [('tree', '^{tree}'), ('sdk', ':' + SDK), ('contract', ':shared/plugins/contract/v1')]:
        if git('rev-parse', REV + ref).decode().strip() != LOCK[key]:
            raise SystemExit('Core lock mismatch / Core 版本不符')
    subprocess.run(['tar', '-xf', '-', '-C', work], input=git('archive', REV, SDK), timeout=15, check=True)
    shutil.copyfile(ROOT / 'go.mod', work / 'go.mod')
    for directory in ['cmd', 'internal']:
        shutil.copytree(ROOT / directory, work / directory)
    env = dict(os.environ, GOWORK='off', GOPROXY='off', GOTOOLCHAIN='local', GOFLAGS='',
               CGO_ENABLED='1', MACOSX_DEPLOYMENT_TARGET='13.0', CGO_CFLAGS='-O2 -mmacosx-version-min=13.0',
               CGO_LDFLAGS='-mmacosx-version-min=13.0')

    def go(*args):
        subprocess.run(['go', *args], cwd=work, env=env, timeout=90, check=True)

    # jsontext is experimental in Go 1.26; newer vet requires a 1.27
    # language directive. Adjust only temporary module metadata, not sources.
    toolchain = subprocess.check_output(['go', 'env', 'GOVERSION'], cwd=work, env=env, text=True, timeout=10)
    if toolchain.startswith('go1.26.'):
        env['GOEXPERIMENT'] = 'jsonv2'
        go('mod', 'edit', '-go=1.26.0', work / SDK / 'go.mod')
    else:
        go('mod', 'edit', '-go=1.27.0')
        go('mod', 'edit', '-go=1.27.0', work / SDK / 'go.mod')
    go('mod', 'edit', '-replace=github.com/Lithe-IDEA/Lithe-core-rust/' + SDK + '=./' + SDK)
    if check:
        go('test', '-count=1', '-timeout=15s', './...')
        go('vet', './...')
    exe = work / 'alma-agent'
    go('build', '-trimpath', '-buildvcs=false', '-ldflags=-s -w', '-o', exe, './cmd/agent')
    subprocess.run(['codesign', '--verify', exe], timeout=10, check=True)
    pack(work / PLUGIN, [('plugin.json', ROOT / 'plugin.json', 0o644), ('bin/alma-agent', exe, 0o755)])
    if check:
        subprocess.run([sys.executable, '-B', ROOT / 'tests/plugin.py', work / PLUGIN], timeout=60, check=True)
    target = ROOT.parent / PLUGIN
    (work / PLUGIN).replace(target)
    print(PLUGIN, hashlib.sha256(target.read_bytes()).hexdigest())


if __name__ == '__main__':
    with tempfile.TemporaryDirectory(dir=ROOT) as tmp:
        build(Path(tmp), '--test' in sys.argv)
