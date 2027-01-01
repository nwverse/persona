"""Opt-in real PostgreSQL backup acceptance, always in an owned temporary cluster.

PERSONA_TEST_POSTGRES_BIN=/path/to/postgres/bin python3 -B -m unittest -v scripts/test/test_web_development_postgres.py
No existing database or network listener is used. The binaries must already be installed.
"""
import json
import os
from pathlib import Path
import secrets
import shlex
import subprocess
import sys
import tempfile
import time
import unittest
from urllib.parse import quote, urlencode

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "server/internal/update"))
import webdev  # noqa: E402
BIN = os.environ.get("PERSONA_TEST_POSTGRES_BIN")


@unittest.skipUnless(BIN, "set PERSONA_TEST_POSTGRES_BIN for isolated real PostgreSQL acceptance")
class PostgreSQLBackup(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory(prefix="persona-backup-postgres-")
        cls.addClassCleanup(cls.temp.cleanup)
        cls.root = Path(cls.temp.name)
        cls.socket = Path('/tmp/persona-backup-pg-' + str(os.getpid()))
        cls.socket.symlink_to(cls.root, target_is_directory=True)
        cls.addClassCleanup(cls.socket.unlink)
        cls.password = secrets.token_hex(16) + ":/@'\\"
        password_file = cls.root / "password"
        password_file.write_text(cls.password + "\n"); password_file.chmod(0o600)
        cls.env = {k: v for k, v in os.environ.items() if not k.startswith("PG")}
        cls.env.update(PATH=BIN + os.pathsep + cls.env["PATH"])
        def command(name, *args):
            return subprocess.run([str(Path(BIN) / name), *args], env=cls.env, capture_output=True, timeout=30)
        result = command('initdb', '-D', str(cls.root/'cluster'), '--username=fixture', '--auth-local=scram-sha-256', '--auth-host=reject', '--pwfile='+str(password_file))
        if result.returncode: raise RuntimeError("isolated initdb failed; no shared fallback allowed")
        result = command('pg_ctl', '-D', str(cls.root/'cluster'), '-l', str(cls.root/'server.log'), '-o',
                         f"-c listen_addresses='' -c unix_socket_directories='{cls.socket}' -p 54327 -c shared_buffers=16MB -c max_connections=8", '-w', 'start')
        if result.returncode: raise RuntimeError("isolated PostgreSQL start failed")
        def stop():
            result = command('pg_ctl', '-D', str(cls.root/'cluster'), '-m', 'immediate', '-w', 'stop')
            if result.returncode: raise RuntimeError("owned PostgreSQL did not stop")
        cls.addClassCleanup(stop)
        # Pin safe defaults as well: even a broken URI parser cannot reach another cluster.
        cls.env.update(PGHOST=str(cls.socket), PGPORT='54327', PGUSER='fixture', PGPASSWORD=cls.password, PGDATABASE='postgres')
        for database in ('source', 'restored_uri', 'restored_keywords'):
            result = command('psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-c', 'CREATE DATABASE '+database)
            if result.returncode: raise RuntimeError("isolated database creation failed")
        result = command('psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-d', 'source', '-c',
                         "CREATE TABLE history(id integer PRIMARY KEY, body text); INSERT INTO history VALUES (1,'synthetic saved history'), (2,'synthetic second row')")
        if result.returncode: raise RuntimeError("synthetic history setup failed")
        # Record the exact command lines without depending on /proc.
        cls.shims = cls.root / 'shims'
        cls.shims.mkdir()
        cls.command_lines = cls.root / 'command-lines'
        for name in ('psql', 'pg_dump', 'pg_restore'):
            shim = cls.shims / name
            shim.write_text(f"#!/bin/sh\nprintf '%s ' {name} \"$@\" >>{shlex.quote(str(cls.command_lines))}\n"
                            f"exec {shlex.quote(str(Path(BIN) / name))} \"$@\"\n")
            shim.chmod(0o700)
        cls.env['PATH'] = os.pathsep.join((str(cls.shims), BIN, cls.env['PATH']))
        print('Real backup fixture:', subprocess.check_output([str(Path(BIN)/'pg_dump'), '--version'], text=True).strip(), flush=True)

    def sql(self, query, database='source'):
        result = subprocess.run([str(Path(BIN)/'psql'), '-XAt', '-v', 'ON_ERROR_STOP=1', '-d', database, '-c', query],
                                env=self.env, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, 'isolated SQL failed')
        return result.stdout.strip()

    def exercise(self, keywords=False):
        tag = 'keywords' if keywords else 'uri'
        app = 'persona_backup_fixture_' + tag
        if keywords:
            def escaped(value): return "'" + value.replace('\\', '\\\\').replace("'", "\\'") + "'"
            dsn = ' '.join(k+'='+escaped(v) for k,v in {'host':str(self.socket), 'port':'54327', 'user':'fixture',
                       'password':self.password, 'dbname':'source', 'sslmode':'disable', 'application_name':app,
                       'connect_timeout':'3', 'options':'-c statement_timeout=10000'}.items())
        else:
            dsn = 'postgresql://fixture:'+quote(self.password, safe='')+'@/source?'+urlencode({
                'host':str(self.socket), 'port':'54327', 'sslmode':'disable', 'application_name':app,
                'connect_timeout':'3', 'options':'-c statement_timeout=10000'}, quote_via=quote)
        runtime = self.root / tag
        (runtime/'data').mkdir(parents=True)
        (runtime/'data/history.txt').write_text('synthetic file history')
        (runtime/'hub.json').write_text(json.dumps({'database_url':dsn})); (runtime/'hub.json').chmod(0o600)
        program = runtime/'personad'; program.write_bytes(b'synthetic installed program')
        request = {'operation':'backup', 'runtime':str(runtime), 'hub_database':dsn,
                   'executables':{'personad':str(program)}, 'candidate':{'commit':'a'*40},
                   'result':str(runtime/'result.json'), 'config':{'backup':{
                       'quiesce':[sys.executable,'-c','pass'], 'resume':[sys.executable,'-c','pass']}}}
        result = subprocess.run([sys.executable, str(ROOT/'server/internal/update/webdev.py')], env=self.env,
                                input=json.dumps(request), capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, 'real helper backup failed (private output withheld)')
        command_lines = self.command_lines.read_text()
        for command in ('psql --no-psqlrc', 'pg_dump --format=custom', 'pg_restore --list'):
            self.assertIn(command, command_lines)
        for output in (command_lines, result.stdout, result.stderr):
            for private in (self.password, quote(self.password, safe=''), dsn):
                self.assertNotIn(private, output)
        receipt = json.loads((runtime/'result.json').read_text())
        self.assertNotIn(self.password, json.dumps(receipt))
        archive = runtime/'update/development-backups'/receipt['id']/'database-0.dump'
        result = subprocess.run([str(Path(BIN)/'pg_restore'), '--exit-on-error', '--no-owner', '--no-acl',
                                 '--dbname=restored_'+tag, str(archive)], env=self.env, capture_output=True, timeout=20)
        self.assertEqual(result.returncode, 0, 'real custom dump could not be restored into the fresh synthetic database')
        expected='1|synthetic saved history\n2|synthetic second row'
        self.assertEqual(self.sql('SELECT * FROM history ORDER BY id', 'restored_'+tag), expected)
        self.assertEqual(self.sql('SELECT * FROM history ORDER BY id', 'source'), expected)
        server_log = (self.root/'server.log').read_text()
        self.assertNotIn(self.password, server_log)
        self.assertNotIn(quote(self.password, safe=''), server_log)

    def test_invalid_uri_is_rejected_before_writer_pause_without_secret_output(self):
        runtime = self.root / 'invalid'
        (runtime/'data').mkdir(parents=True)
        dsn = 'postgresql://fixture:'+quote(self.password, safe='')+'@/source?'+urlencode({
            'host':str(self.socket), 'port':'54327', 'unsupported_parameter':self.password}, quote_via=quote)
        (runtime/'hub.json').write_text(json.dumps({'database_url':dsn})); (runtime/'hub.json').chmod(0o600)
        paused = runtime/'paused'
        request = {'operation':'backup', 'runtime':str(runtime), 'hub_database':dsn,
                   'candidate':{'commit':'a'*40}, 'result':str(runtime/'result.json'),
                   'config':{'backup':{'quiesce':[sys.executable,'-c',"import pathlib; pathlib.Path("+repr(str(paused))+").touch()"],
                                       'resume':[sys.executable,'-c','pass']}}}
        result = subprocess.run([sys.executable,str(ROOT/'server/internal/update/webdev.py')],
                                env=self.env, input=json.dumps(request), capture_output=True, text=True, timeout=10)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn(self.password, result.stdout+result.stderr)
        self.assertNotIn(quote(self.password, safe=''), result.stdout+result.stderr)
        self.assertFalse(paused.exists())
        self.assertFalse((runtime/'update/development-backups').exists())

    def test_uri_query_credentials_and_real_dump_restore(self): self.exercise()
    def test_keyword_parameters_and_real_dump_restore(self): self.exercise(keywords=True)

    def database(self, name, setup):
        self.sql('CREATE DATABASE ' + name, 'postgres')
        self.sql(setup, name)
        return dict(self.env, PGDATABASE=name)

    def waiting(self, name):
        return self.sql(f"SELECT count(*) FROM pg_stat_activity WHERE datname='{name}' AND wait_event_type='Lock'", 'postgres')

    def test_dump_reads_the_pinned_point_after_writers_resume(self):
        env = self.database('pinned', "CREATE TABLE history(id serial, body text); INSERT INTO history(body) VALUES ('before');"
                            ' CREATE SCHEMA "odd name"; CREATE TABLE "odd name"."Quoted ""table"(n int)')
        # Shorter than the dump below has to wait: the pinned session must not be ended for being idle.
        self.sql("ALTER DATABASE pinned SET idle_in_transaction_session_timeout='200ms'", 'postgres')
        target = self.root / 'pinned.dump'
        progress = webdev.Progress('backing_up')
        progress.step('database_dump')
        old = dict(os.environ)
        self.addCleanup(lambda: (os.environ.clear(), os.environ.update(old)))
        os.environ['PATH'] = env['PATH']
        with webdev.pinned_database(env) as point:
            self.sql("INSERT INTO history(body) VALUES ('after')", 'pinned')
            for statement in ('TRUNCATE history', 'DROP TABLE "odd name"."Quoted ""table"'):
                blocked = subprocess.run([str(Path(BIN)/'psql'), '-X', '-c', "SET lock_timeout='100ms'", '-c', statement],
                                         env=env, capture_output=True, text=True, timeout=10)
                self.assertIn('lock timeout', blocked.stderr, statement)
            time.sleep(.6)
            webdev.dump_database(target, env, point, progress, 0, '--compress=1', lambda: None)
        self.sql('TRUNCATE history', 'pinned')  # The pin released its locks.
        self.sql('CREATE DATABASE restored_pinned', 'postgres')
        subprocess.run([str(Path(BIN)/'pg_restore'), '--exit-on-error', '--no-owner', '--dbname=restored_pinned', str(target)],
                       env=self.env, check=True, capture_output=True, timeout=20)
        self.assertEqual(self.sql('SELECT body FROM history', 'restored_pinned'), 'before')
        with self.assertRaises(subprocess.CalledProcessError):  # A released point is refused, never read later.
            webdev.dump_database(target, env, point, progress, 0, '--compress=1', lambda: None)

    def test_dump_behind_a_waiting_exclusive_lock_fails_and_releases_its_own(self):
        env = self.database('queued', "CREATE TABLE history(body text); INSERT INTO history VALUES ('kept')")
        runtime = self.root / 'queued'
        (runtime/'data').mkdir(parents=True)
        (runtime/'data/history.txt').write_text('synthetic file history')
        (runtime/'hub.json').write_text(json.dumps({'database_url':'queued'}))
        program = runtime/'personad'; program.write_bytes(b'synthetic installed program')
        # Resume only once another session is queued for an exclusive lock. It waits for the pin, the dump waits
        # behind it, and the pin waits for the dump. PostgreSQL sees no deadlock there.
        resume = self.root / 'resume-queued'
        resume.write_text(f"""#!{sys.executable}
import subprocess, time
psql = [{str(Path(BIN)/'psql')!r}, '-XAt', '-c']
subprocess.Popen([*psql, 'ALTER TABLE history ADD COLUMN later int'], start_new_session=True,
                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
deadline = time.monotonic() + 10
while time.monotonic() < deadline:
    if subprocess.check_output([*psql, "SELECT count(*) FROM pg_stat_activity WHERE datname='queued' AND wait_event_type='Lock'"]) == b'1\\n':
        raise SystemExit(0)
    time.sleep(.02)
raise SystemExit(3)
""")
        resume.chmod(0o700)
        request = {'operation':'backup', 'runtime':str(runtime), 'hub_database':'queued', 'result':str(runtime/'result.json'),
                   'executables':{'personad':str(program)}, 'candidate':{'commit':'a'*40},
                   'config':{'backup':{'quiesce':[sys.executable,'-c','pass'], 'resume':[str(resume)]}}}
        started = time.monotonic()
        result = subprocess.run([sys.executable, str(ROOT/'server/internal/update/webdev.py')], env=env,
                                input=json.dumps(request), capture_output=True, text=True, timeout=60)
        elapsed = time.monotonic() - started
        limit = webdev.DUMP_LOCK_TIMEOUT_MS / 1000
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(json.loads((runtime/'failure.json').read_text())['reason'], 'command')
        self.assertGreaterEqual(elapsed, limit, result.stderr)
        self.assertLess(elapsed, limit + 15)
        store = runtime/'update/development-backups'
        self.assertEqual([p.name for p in store.iterdir()], ['.lock'])
        deadline = time.monotonic() + 5
        while self.waiting('queued') != '0' and time.monotonic() < deadline:
            time.sleep(.02)
        self.assertEqual(self.sql("SELECT body, later IS NULL FROM history", 'queued'), 'kept|t')

    def test_named_assistant_database_takes_precedence_over_saved_url(self):
        self.sql('CREATE DATABASE manager_source', 'postgres')
        self.sql('CREATE DATABASE restored_manager', 'postgres')
        self.sql("CREATE TABLE history(body text); INSERT INTO history VALUES ('synthetic manager history')", 'manager_source')
        dsn = 'postgresql://fixture:'+quote(self.password, safe='')+'@localhost/source?'+urlencode({
            'host':str(self.socket), 'port':'54327', 'sslmode':'disable'}, quote_via=quote)
        runtime = self.root / 'manager-inventory'
        manager = runtime / 'managers/assistant'
        manager.mkdir(parents=True)
        (runtime/'hub.json').write_text(json.dumps({'database_url':dsn}))
        # The built-in manager provisions database_name on the effective Hub
        # server before considering a previously saved database_url/container.
        (manager/'manager.json').write_text(json.dumps({
            'database_name':'manager_source', 'database_url':dsn,
            'moved_to_own_database':{'at':'2026-11-16T00:00:00Z'}}))
        program = runtime/'personad'; program.write_bytes(b'synthetic installed program')
        request = {'operation':'backup', 'runtime':str(runtime), 'hub_database':dsn,
                   'executables':{'personad':str(program)}, 'candidate':{'commit':'a'*40},
                   'result':str(runtime/'result.json'), 'config':{'backup':{
                       'quiesce':[sys.executable,'-c','pass'], 'resume':[sys.executable,'-c','pass']}}}
        result = subprocess.run([sys.executable,str(ROOT/'server/internal/update/webdev.py')],
                                env=self.env, input=json.dumps(request), capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode, 0, 'real manager backup failed (private output withheld)')
        self.assertNotIn(self.password, result.stdout+result.stderr)
        receipt = json.loads((runtime/'result.json').read_text())
        snapshot = runtime/'update/development-backups'/receipt['id']
        self.assertEqual(json.loads((snapshot/'manifest.json').read_text())['databases'], 2,
                         'backup omitted the live named manager database')
        restored = subprocess.run([str(Path(BIN)/'pg_restore'), '--exit-on-error', '--no-owner', '--no-acl',
                                   '--dbname=restored_manager', str(snapshot/'database-1.dump')],
                                  env=self.env, capture_output=True, timeout=20)
        self.assertEqual(restored.returncode, 0, 'manager dump could not be restored')
        self.assertEqual(self.sql('SELECT body FROM history', 'restored_manager'), 'synthetic manager history')
        self.assertEqual(self.sql('SELECT body FROM history', 'manager_source'), 'synthetic manager history')


if __name__ == '__main__': unittest.main()
