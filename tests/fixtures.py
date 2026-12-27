"""Synthetic-only inputs shared by the packaged SDK and C ABI tests."""
import hashlib
from pathlib import Path
import zipfile

DATABASE = 'Library/Application Support/alma/chat_threads.db'
PID = 'io.github.xiaoyumuxi.alma-agent'
KEY = PID + '/alma'
TARGET = dict(pluginID=PID, agentID='alma')


def unpack(archive, root):
    with zipfile.ZipFile(archive) as z:
        assert sorted(z.namelist()) == ['bin/alma-agent', 'plugin.json']
        for info in z.infolist():
            path = Path(z.extract(info, root))
            path.chmod(info.external_attr >> 16 & 0o555)


def digest(root):
    return {p: (hashlib.sha256(p.read_bytes()).digest(), p.stat().st_mtime_ns)
            for p in root.rglob('*') if p.is_file()}


def seed(db):
    db.executescript('''
        PRAGMA journal_mode=WAL;
        PRAGMA wal_autocheckpoint=0;
        CREATE TABLE chat_threads(id TEXT PRIMARY KEY,title,metadata,is_incognito);
        INSERT INTO chat_threads VALUES ('PRIVATE1','PRIVATE','{}',0),('PRIVATE2','PRIVATE',NULL,0),
            ('x','PRIVATE','{}',1),('y','task','{"isCron":true}',0),('z','⏰ Cron: demo','{}',0),('bad','task','{',0);
        CREATE TABLE usage_records(id TEXT,thread_id,timestamp,model,provider_id,input_tokens,output_tokens,
                                   cached_input_tokens,cache_write_input_tokens,reasoning_tokens);
        CREATE TABLE aux_usage_records AS SELECT * FROM usage_records LIMIT 0;
        PRAGMA wal_checkpoint(TRUNCATE);
        INSERT INTO usage_records VALUES ('PRIVATE-A','PRIVATE1','2025-03-01T00:00:00.123Z','PRIVATE:m','PRIVATE',100,20,50,20,10);
        INSERT INTO usage_records SELECT * FROM usage_records;
        INSERT INTO aux_usage_records VALUES ('PRIVATE-A','PRIVATE2','2025-03-01T01:00:00+01:00','plugin:PRIVATE:provider:n','plugin',12,4,2,0,1);
    ''')
    for name in ['x', 'y', 'z', 'bad', 'orphan', None]:
        db.execute('INSERT INTO usage_records VALUES(?,?,?,NULL,NULL,999,0,0,0,0)',
                   (name, name, '2025-03-02T00:00:00Z'))
    db.commit()
