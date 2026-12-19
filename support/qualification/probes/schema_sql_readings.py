#!/usr/bin/env python3
"""Capture the schema SQL readings the e2e audit contract is witnessed by.

The executor's schema commands are run against disposable PostgreSQL 17 and
MySQL 8.4 servers that journal every statement they receive, one isolated
command per journal, following testdata/e2e/readings/schema-diagnostics.md.
With --postgresql-line, --mysql-line or --mariadb-line it runs the stale-plan
sequence on an added line from support/databases.json instead, and keeps the
readings that witness each diagnostic operation on that server.
The journals are written in the shape the checked-in readings use, with the
executor's client address rewritten to the address those readings name, so a
reading taken with the pinned executor can be compared byte for byte with the
file it replaces. Run it once with the executor the readings were taken with
(--compare) to show the procedure reproduces them, then with the new one.

It removes only the containers, the network and the temporary files it
created, on every way out a process can still act on: SIGTERM and SIGHUP end
it the way an interrupt does. A removal that fails or hangs is reported with
the name to remove by hand, and no command it sends a daemon runs unbounded.
"""

import argparse
import binascii
import json
from pathlib import Path
import re
import secrets
import shutil
import signal
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[3]
FIXTURES = ROOT / 'testdata/e2e'
SERVERS = {
    'postgresql': 'postgres:17-alpine@sha256:18cfe3ef5e6815560c98237d6216d1e5119702fb0f3894c8785dd58b8bbe5d73',
    'mysql': 'mysql:8.4@sha256:b3b90af2a6552ae30c266fdb7d5dd55f3afb72404bb78d37fe8a23eb857fd3fb',
}
# The readings an added line keeps, and the operation each witnesses.
LINE_WITNESSES = (('drift-observe', 'observe'), ('drift-plan', 'plan'), ('drift-stale-apply', 'stale-apply'))
# What a line of another server keeps beyond them. MariaDB reads each table with
# SHOW CREATE TABLE, so the table the exclusion rows keep outside the managed
# scope has statements of its own, and only an exclusion reading sends them.
SERVER_WITNESSES = {'mariadb': (('exclusion-wide-observe', 'observe'), ('exclusion-wide-plan', 'plan'))}
# The client each server's image ships. MariaDB's has no mysql since 11.0.
CLIENTS = {'mysql': 'mysql', 'mariadb': 'mariadb'}
DATABASE = 'ptah_audit_schema'
ACCOUNT = 'ptah_audit'
AUDIT_HOST = '172.19.0.3'
CONTROL_V3 = "INSERT INTO e2e_widgets (id, name, note) VALUES (701, 'identity-control', 'preserved-identity-row')"
CONTROL_V1 = "INSERT INTO e2e_widgets (id, name) VALUES (701, 'identity-control')"
# The table the exclusion scenario keeps outside the managed scope, as the
# lifecycle creates it.
EXCLUDED = ['CREATE TABLE e2e_excluded_policy_keep (id bigint NOT NULL PRIMARY KEY, note varchar(255))',
            "INSERT INTO e2e_excluded_policy_keep VALUES (701, 'outside-managed-scope')"]
# The login a documented reading connects as on PostgreSQL. On MySQL it keeps
# ACCOUNT, so every MySQL reading names the same account.
LOGIN = 'ptah_documented'
DATABASES_PAGE = ROOT / 'docs/site/src/content/docs/support/databases.md'
# The stale-plan readings a documented capture keeps: the ones that witness the
# contract.
DOCUMENTED_DRIFT = {'drift-stale-apply', 'drift-observe', 'drift-plan', 'drift-validate-plan'}
OBSERVE = ['schema', 'drift', '--schema-file', '/desired.sql', '--format', 'json']
PLAN = ['schema', 'plan', '--schema-file', '/desired.sql', '--output', '/tmp/plan.json', '--json']
APPLY = ['schema', 'apply', '--plan', '/plan.json', '--auto-approve', '--json']
# Every command sent to a daemon ends within a bound. On a host where database
# containers hang, a docker exec can hang with them, and an unbounded one holds
# the run and every container it made until someone kills it. The bound is long
# enough for a first pull of a server image; a command that runs past it has
# hung. A readiness probe gets a short one, because one that hangs is a server
# that did not answer, and the start's own deadline decides what that means.
COMMAND_TIMEOUT = 600
PROBE_TIMEOUT = 10


class CommandTimeout(RuntimeError):
    """A command that did not finish within its bound."""


def run(argv, data=None, check=True, timeout=COMMAND_TIMEOUT):
    try:
        result = subprocess.run(argv, input=data, capture_output=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        raise CommandTimeout(f"{' '.join(argv[:4])} did not finish within {timeout} seconds") from None
    if check and result.returncode:
        raise RuntimeError(f"{' '.join(argv[:4])} exited {result.returncode}: {result.stderr.decode()[-400:]}")
    return result


def documented_statements(engine, database, login):
    """The statements the databases page shows for engine, naming database and login.

    A documented reading creates its login from the page itself, so it reads
    under the authority the page tells a person to grant and no other.
    """
    heading = '## PostgreSQL authority' if engine == 'postgresql' else '## MySQL authority'
    page = DATABASES_PAGE.read_text()
    section = page[page.index(heading) + len(heading):]
    section = section[:section.index('\n## ')]
    block = re.search(r'```sql\n(.*?)```', section, re.S).group(1)
    if engine == 'postgresql':
        return re.sub(r'\bptah\b', login, re.sub(r'\bapp\b', database, block))
    # A database-level grant reads an unescaped _ or % as a wildcard, as the
    # page says, so the database is named the way the page tells a person to.
    escaped = database.replace('_', '\\_').replace('%', '\\%')
    return block.replace('`app`', f'`{escaped}`').replace("'ptah'@'%'", f"'{login}'@'%'")


class Lab:
    """One disposable server, its network, and the executor runs against it.

    A documented Lab connects the executor as the login the databases page
    shows. On PostgreSQL the login creates the setup's files and so owns what
    they create, and the server's superuser runs the setup's statements, as the
    e2e rows do. On MySQL root creates both, and the account holds only the
    page's grant.
    """

    def __init__(self, context, engine, image, database=DATABASE, address=AUDIT_HOST, server_image=None, documented=False,
                 server=None):
        self.engine, self.image, self.database, self.address = engine, image, database, address
        self.documented = documented
        self.server_image = server_image or SERVERS[engine]
        # The MariaDB image takes the MYSQL_ variables the MySQL one does, and
        # journals into the same mysql.general_log; only its client differs.
        self.client = CLIENTS.get(server or engine)
        self.docker = ['docker', '--context', context]
        self.name = f'ptah-sql-readings-{engine}-{secrets.token_hex(4)}'
        self.password = secrets.token_hex(16)
        self.created = []

    def __enter__(self):
        # A with statement calls __exit__ only after __enter__ has returned, so
        # a start that fails or is interrupted removes here what it created.
        try:
            self.start()
        except BaseException:
            self.__exit__()
            raise
        return self

    def start(self):
        # The executor's saved plans go here, and leave with the Lab.
        self.scratch = Path(tempfile.mkdtemp(prefix=self.name + '-'))
        self.created.append(('directory', self.scratch))
        # Each is registered before it is made: a docker run that fails can
        # still leave its container behind.
        self.created.append(('network', self.name))
        run(self.docker + ['network', 'create', self.name])
        server = self.name + '-server'
        self.created.append(('container', server))
        self.server = server
        if self.engine == 'postgresql':
            run(self.docker + ['run', '-d', '--name', server, '--network', self.name,
                               '-e', f'POSTGRES_USER={ACCOUNT}', '-e', f'POSTGRES_PASSWORD={self.password}', '-e', f'POSTGRES_DB={self.database}',
                               self.server_image, '-c', 'log_statement=all', '-c', 'logging_collector=on',
                               '-c', 'log_destination=jsonlog', '-c', 'log_directory=/tmp/pglog', '-c', 'log_filename=pg'])
        else:
            account = [] if self.documented else ['-e', f'MYSQL_USER={ACCOUNT}', '-e', f'MYSQL_PASSWORD={self.password}']
            run(self.docker + ['run', '-d', '--name', server, '--network', self.name,
                               '-e', f'MYSQL_ROOT_PASSWORD={self.password}', '-e', f'MYSQL_DATABASE={self.database}',
                               *account, self.server_image, '--general-log=1', '--log-output=TABLE'])
        deadline = time.time() + 180
        while time.time() < deadline:
            # Over TCP: the image's temporary init server listens on the
            # socket alone and answers a socket probe just before it stops.
            probe = ['pg_isready', '-h', '127.0.0.1', '-U', ACCOUNT, '-d', self.database] if self.engine == 'postgresql' else \
                [self.client, '-h127.0.0.1', '-uroot', f'-p{self.password}', '-e', 'SELECT 1']
            try:
                answered = run(self.docker + ['exec', server] + probe, check=False, timeout=PROBE_TIMEOUT).returncode == 0
            except CommandTimeout:
                answered = False
            if answered:
                break
            time.sleep(2)
        else:
            raise RuntimeError(f'{self.engine} did not start')
        if self.documented:
            self.document()
        if self.engine == 'mysql':
            # The image's own initialization connected through the socket; the
            # journal begins empty for the readings.
            self.sql('TRUNCATE mysql.general_log', root=True)

    def document(self):
        """Create the documented login, holding what the page shows and nothing else."""
        if self.engine == 'postgresql':
            # A new database grants CONNECT and TEMPORARY to PUBLIC; revoked, the
            # login holds only what the page grants it.
            self.sql(f'REVOKE ALL ON DATABASE {self.database} FROM PUBLIC;\n'
                     + documented_statements('postgresql', self.database, LOGIN)
                     + f"ALTER ROLE {LOGIN} PASSWORD '{self.password}';\n")
            return
        self.sql(f"CREATE USER '{ACCOUNT}'@'%' IDENTIFIED BY '{self.password}';\n"
                 + documented_statements('mysql', self.database, ACCOUNT), root=True)

    def __exit__(self, *_):
        for kind, name in reversed(self.created):
            self.remove(kind, name)

    def remove(self, kind, name):
        """Remove one thing the Lab made. A removal that fails or hangs is reported and the rest still go."""
        if kind == 'directory':
            shutil.rmtree(name, ignore_errors=True)
            return
        # Both succeed on something that does not exist, so a failure here is
        # one that leaves the object behind: a daemon gives up killing a
        # container it cannot stop, and a network that still has it attached
        # stays too.
        argv = self.docker + (['rm', '-f', '-v', name] if kind == 'container' else ['network', 'rm', '-f', name])
        try:
            result = run(argv, check=False)
        except CommandTimeout as error:
            print(f'{error}; remove the {kind} {name} by hand', file=sys.stderr)
            return
        if result.returncode:
            print(f"{' '.join(argv[:4])} exited {result.returncode}: {result.stderr.decode()[-400:]}; "
                  f'remove the {kind} {name} by hand', file=sys.stderr)

    def sql(self, text, root=False, login=False):
        """Run text as ACCOUNT, as MySQL's root with root, or on PostgreSQL as LOGIN with login."""
        if self.engine == 'postgresql':
            role = LOGIN if login else ACCOUNT
            return run(self.docker + ['exec', '-i', self.server, 'psql', '-q', '-v', 'ON_ERROR_STOP=1', '-U', role, '-d', self.database],
                       text.encode()).stdout
        user = ['-uroot', f'-p{self.password}'] if root else [f'-u{ACCOUNT}', f'-p{self.password}', self.database]
        return run(self.docker + ['exec', '-i', self.server, self.client, '-N', '-B'] + user, text.encode()).stdout

    def admin(self, text):
        """Run text in the database as the role that changes it behind the executor's back.

        That is ACCOUNT, except that a documented MySQL account cannot create or
        change rows, so root does it there.
        """
        if self.engine == 'mysql' and self.documented:
            return self.sql(f'USE {self.database};\n' + text, root=True)
        return self.sql(text)

    def seed(self, *files, statements=()):
        for name in files:
            if self.documented and self.engine == 'postgresql':
                self.sql((FIXTURES / name).read_text(), login=True)
            else:
                self.admin((FIXTURES / name).read_text())
        for statement in statements:
            self.admin(statement + ';')

    def mark(self):
        if self.engine == 'postgresql':
            return int(run(self.docker + ['exec', self.server, 'sh', '-c', 'wc -l < /tmp/pglog/pg.json']).stdout.decode().strip() or 0)
        return self.sql("SELECT COALESCE(MAX(event_time), '1970-01-01') FROM mysql.general_log", root=True).decode().strip()

    def journal(self, since):
        """The executor's records after a mark, rewritten to the readings' client address."""
        if self.engine == 'postgresql':
            raw = run(self.docker + ['exec', self.server, 'sh', '-c', f'tail -n +{since + 1} /tmp/pglog/pg.json']).stdout.decode()
            rows = []
            for line in raw.splitlines():
                record = json.loads(line)
                if record.get('remote_host') in (None, '[local]') or record.get('message') is None:
                    continue
                row = {'dbname': record.get('dbname'), 'remote_host': self.address, 'message': record['message']}
                for key in ('statement', 'detail'):
                    if record.get(key) is not None:
                        row[key] = record[key]
                rows.append(row)
            return rows
        # root is the lab's own client, never the executor's. A readiness probe
        # abandoned at its bound keeps running in the server's container and
        # can connect after a later mark, so it is left out by account.
        query = ("SELECT DATE_FORMAT(event_time, '%Y-%m-%dT%H:%i:%s.%f'), command_type, user_host, thread_id, HEX(argument) "
                 f"FROM mysql.general_log WHERE event_time > '{since}' AND user_host NOT LIKE '%localhost%' "
                 "AND user_host LIKE '%@  [%' AND user_host NOT LIKE 'root[%' ORDER BY event_time, thread_id")
        rows = []
        for line in self.sql(query, root=True).decode().splitlines():
            stamp, command, client, thread, argument = line.split('\t')
            host = client[client.rindex('[') + 1:client.rindex(']')]
            client = client.replace(f'[{host}]', f'[{self.address}]')
            argument = binascii.unhexlify(argument).replace(host.encode(), self.address.encode()).hex().upper()
            rows.append({'time': stamp, 'type': command, 'client': client, 'thread': int(thread), 'argumentHex': argument})
        return rows

    def ptah(self, args, desired=None, plan=None, environment=None, files=None):
        """Run one executor command; return its exit code, journal and saved plan."""
        container = self.name + '-ptah-' + secrets.token_hex(3)
        role = LOGIN if self.documented and self.engine == 'postgresql' else ACCOUNT
        url = (f'postgres://{role}:{self.password}@{self.server}:5432/{self.database}?sslmode=disable'
               if self.engine == 'postgresql' else f'mysql://{role}:{self.password}@{self.server}:3306/{self.database}')
        env = ['-e', f'PTAH_DB_URL={url}']
        for key, value in (environment or {}).items():
            env += ['-e', f'{key}={value}']
        try:
            run(self.docker + ['create', '--name', container, '--network', self.name] + env + [self.image] + args)
            if desired:
                run(self.docker + ['cp', str(FIXTURES / desired), container + ':/desired.sql'])
            if plan:
                run(self.docker + ['cp', str(plan), container + ':/plan.json'])
            for target, source in (files or {}).items():
                run(self.docker + ['cp', str(source), container + ':' + target])
            mark = self.mark()
            time.sleep(1.1)
            code = run(self.docker + ['start', '-a', container], check=False).returncode
            time.sleep(1.1)
            journal = self.journal(mark)
            saved = None
            if '--output' in args:
                target = self.scratch / (container + '.json')
                if run(self.docker + ['cp', container + ':/tmp/plan.json', str(target)], check=False).returncode == 0:
                    saved = target
            return code, journal, saved
        finally:
            self.remove('container', container)


def scenarios(engine):
    """Each reading: its file stem, the setup, and the command sequence that produces it."""
    v1, v2, v3, v4, fault = (f'{engine}-{name}.sql' for name in ('v1', 'v2', 'v3', 'v4', 'fault-v1'))
    populated = dict(files=(v3,), statements=(CONTROL_V3,))
    excluded = dict(files=(v3,), statements=(CONTROL_V3,) + tuple(EXCLUDED))
    documented = dict(excluded, documented=True)
    return [
        ('', populated, [('observe', OBSERVE, fault), ('plan', PLAN, fault)]),
        ('destructive-', populated, [('observe', OBSERVE, v4), ('plan', PLAN, v4)]),
        ('exclusion-wide-', dict(files=(v3,), statements=(CONTROL_V3,) + tuple(EXCLUDED)),
         [('observe', OBSERVE, fault), ('plan', PLAN, fault)]),
        ('exclusion-narrow-', dict(files=(v3,), statements=(CONTROL_V3,) + tuple(EXCLUDED)),
         [('observe', OBSERVE, fault), ('plan', PLAN + ['--exclude=e2e_excluded_policy_keep'], fault)]),
        ('initial-v1-', dict(files=(), statements=()), [('observe', OBSERVE, v1), ('plan', PLAN, v1)]),
        ('tag-v2-', dict(files=(v1,), statements=(CONTROL_V1,)), [('observe', OBSERVE, v2), ('plan', PLAN, v2)]),
        ('tag-v3-', dict(files=(v1,), statements=(CONTROL_V1,)), [('observe', OBSERVE, v3), ('plan', PLAN, v3)]),
        # The exclusion row connects as the login support/databases.md shows,
        # and another role creates the excluded table.
        ('documented-exclusion-wide-', documented, [('observe', OBSERVE, fault), ('plan', PLAN, fault)]),
        ('documented-exclusion-narrow-', documented,
         [('observe', OBSERVE, fault), ('plan', PLAN + ['--exclude=e2e_excluded_policy_keep'], fault)]),
    ]


def write(out, name, rows, outcome, results):
    (out / name).write_text(''.join(json.dumps(row) + '\n' for row in rows))
    results[name] = {'exitCode': outcome, 'records': len(rows)}


def capture(context, image, engine, out):
    """Write every reading for one engine into out and return what each command did."""
    results = {}
    for variant, setup, steps in scenarios(engine):
        with Lab(context, engine, image, documented=setup.get('documented', False)) as lab:
            lab.seed(*setup['files'], statements=setup['statements'])
            for operation, args, desired in steps:
                code, rows, saved = lab.ptah(args, desired=desired)
                write(out, f'{engine}-schema-{variant}{operation}.jsonl', rows, code, results)
                if variant.startswith('exclusion') and operation == 'plan':
                    if saved is None:
                        raise RuntimeError(f'{engine} {variant} saved no plan')
                    (out / f'{engine}-schema-{variant}plan.json').write_bytes(saved.read_bytes())
    results.update(capture_stale_plan(context, image, engine, out, f'{engine}-schema-'))
    # The drift rows connect as the documented login too.
    results.update(capture_stale_plan(context, image, engine, out, f'{engine}-schema-documented-',
                                      keep=DOCUMENTED_DRIFT, documented=True))
    # A runner Plan reads the plan twice and validates the first read with a
    # dry run under the resource's lock timeout.
    if engine == 'mysql':
        fault, v3 = f'{engine}-fault-v1.sql', f'{engine}-v3.sql'
        for timeout in (45, 60):
            with Lab(context, engine, image) as lab:
                lab.seed(v3, statements=(CONTROL_V3,))
                rows, codes = [], []
                code, part, first = lab.ptah(PLAN, desired=fault)
                rows += part
                codes.append(code)
                code, part, again = lab.ptah(PLAN, desired=fault)
                rows += part
                codes.append(code)
                code, part, _ = lab.ptah(APPLY + ['--dry-run'], plan=first, environment={'PTAH_LOCK_TIMEOUT': f'{timeout}s'})
                rows += part
                codes.append(code)
                write(out, f'mysql-schema-lock-{timeout}-plan.jsonl', rows, max(codes), results)
    return results


def capture_exclusion_wide(context, image, engine, out, stem, server_image=None, server=None):
    """Observe and plan the fault schema beside the table the exclusion rows keep outside the managed scope."""
    results = {}
    variant, setup, steps = next(scenario for scenario in scenarios(engine) if scenario[0] == 'exclusion-wide-')
    with Lab(context, engine, image, server_image=server_image, server=server) as lab:
        lab.seed(*setup['files'], statements=setup['statements'])
        for operation, args, desired in steps:
            code, rows, _ = lab.ptah(args, desired=desired)
            write(out, f'{stem}{variant}{operation}.jsonl', rows, code, results)
    return results


def capture_stale_plan(context, image, engine, out, stem, server_image=None, keep=None, documented=False, server=None):
    """Save a plan, change the database under it, refuse the old plan, then observe, plan, validate and apply afresh."""
    results = {}

    def record(name, rows, code):
        if keep is None or name in keep:
            write(out, f'{stem}{name}.jsonl', rows, code, results)

    fault, v3 = f'{engine}-fault-v1.sql', f'{engine}-v3.sql'
    with Lab(context, engine, image, server_image=server_image, documented=documented, server=server) as lab:
        lab.seed(v3, statements=(CONTROL_V3,))
        code, rows, first = lab.ptah(PLAN, desired=fault)
        record('drift-plan-before', rows, code)
        lab.admin('ALTER TABLE e2e_widgets DROP COLUMN enabled;')
        code, rows, _ = lab.ptah(APPLY, plan=first, environment={'PTAH_LOCK_TIMEOUT': '60s'})
        record('drift-stale-apply', rows, code)
        code, rows, _ = lab.ptah(OBSERVE, desired=fault)
        record('drift-observe', rows, code)
        code, rows, second = lab.ptah(PLAN, desired=fault)
        record('drift-plan', rows, code)
        code, rows, _ = lab.ptah(APPLY + ['--dry-run'], plan=second, environment={'PTAH_LOCK_TIMEOUT': '30s'})
        record('drift-validate-plan', rows, code)
        code, rows, _ = lab.ptah(APPLY, plan=second, environment={'PTAH_LOCK_TIMEOUT': '60s'})
        record('drift-apply-current', rows, code)
    return results


def added_lines(engine):
    """The added lines of engine the catalog declares, as (stem, image, server).

    The stem names the line's readings by its server and release: postgresql-18,
    mysql-9.7, or mariadb-12.3 for a MariaDB line, which runs under engine mysql.
    The server is the engine's own where the row names none.
    """
    catalog = json.loads((ROOT / 'support/databases.json').read_text())
    lines = []
    for line in catalog['added']:
        if line['engine'] == engine:
            server = line.get('server') or engine
            # The release comes before any label, such as a MySQL line's LTS.
            release = line['line'].split()[0].removesuffix('.x')
            lines.append((f"{server}-{release}", line['image'], server))
    return lines


def line_witnesses(server):
    """The readings an added line of server keeps, and the operation each witnesses."""
    return LINE_WITNESSES + SERVER_WITNESSES.get(server, ())


def migration_directory(engine, versions, root):
    """A copy of the repository's migration fixture holding only the given versions."""
    target = Path(root) / f'{engine}-{"-".join(map(str, versions))}'
    target.mkdir(parents=True)
    for source in sorted((FIXTURES / 'migrations' / engine).iterdir()):
        if int(source.name.split('_', 1)[0]) in versions:
            (target / source.name).write_bytes(source.read_bytes())
    return target


def capture_migrations(context, image, engine, out, scratch):
    """The migration History reading and the restored-history refusal reading."""
    results = {}
    status = ['migrations', 'status', '--migrations-dir', '/migrations', '--json']
    up = ['migrations', 'up', '--migrations-dir', '/migrations', '--json'] + (['--tx-mode', 'none'] if engine == 'mysql' else [])
    lock = {'PTAH_MIGRATION_LOCK_TIMEOUT': '30s'}
    every = migration_directory(engine, (1, 2, 3), scratch)
    # History of a database that already has a revision table. Its statements
    # include everything History sends to an empty one, which stops after
    # asking whether the table exists.
    history = ('ptah_e2e_retarget', '10.244.3.97') if engine == 'postgresql' else ('ptah_audit_history', AUDIT_HOST)
    with Lab(context, engine, image, database=history[0], address=history[1]) as lab:
        code, _, _ = lab.ptah(up, files={'/migrations': migration_directory(engine, (1, 2), Path(scratch) / 'history')},
                              environment=lock)
        if code:
            raise RuntimeError(f'{engine}: the first two migrations did not apply')
        code, rows, _ = lab.ptah(status, files={'/migrations': every})
        write(out, f'{engine}-migration-history-audit.jsonl', rows, code, results)
    # Apply 1 and 2, lose 2's column and revision row, then approve only [3]:
    # the selection guard must refuse the [2, 3] Ptah now selects.
    with Lab(context, engine, image, database='ptah_audit_restore') as lab:
        first = migration_directory(engine, (1, 2), scratch)
        code, _, _ = lab.ptah(up, files={'/migrations': first}, environment=lock)
        if code:
            raise RuntimeError(f'{engine}: the first two migrations did not apply')
        lab.sql('ALTER TABLE e2e_migration_widgets DROP COLUMN color; DELETE FROM schema_migrations WHERE version = 2;')
        sequence = Path(scratch) / f'{engine}-approved-3.json'
        sequence.write_text('{"migrations":[{"version":3}]}')
        code, rows, _ = lab.ptah(up + ['--expect-sequence', '/sequence.json'],
                                 files={'/migrations': every, '/sequence.json': sequence}, environment=lock)
        write(out, f'{engine}-restored-history-refusal.jsonl', rows, code, results)
        fresh = Path(scratch) / f'{engine}-approved-2-3.json'
        fresh.write_text('{"migrations":[{"version":2},{"version":3}]}')
        code, _, _ = lab.ptah(up + ['--expect-sequence', '/sequence.json'],
                              files={'/migrations': every, '/sequence.json': fresh}, environment=lock)
        results[f'{engine}-restored-history-control'] = {'exitCode': code, 'records': None}
    return results


# A schema Apply writes its run's id and the time of each entry into
# ptah_schema_apply_log (stokaro/ptah#6014), and every run draws both anew. A
# rerun changes those two values of each entry and nothing else it sends.
# Ptah v0.44.0 names the log by its schema on PostgreSQL, "public"."ptah_schema_apply_log".
APPLY_LOG_COLUMNS = re.compile(r'INSERT\b.*?\bINTO (?:"[^"]+"\.)?[`"]ptah_schema_apply_log[`"] \(([^)]*)\)\s*VALUES \(', re.S)
APPLY_LOG_RERUN_VALUES = ('run_id', 'logged_at')
RERUN_VALUE = '<changes on every run>'


def apply_log_positions(statement):
    """The 0-based positions of the values a rerun changes and where the values begin.

    Any statement other than an INSERT into the apply log gives no positions.
    """
    match = APPLY_LOG_COLUMNS.search(statement)
    if not match:
        return (), None
    columns = [column.strip() for column in match.group(1).split(',')]
    return tuple(columns.index(name) for name in APPLY_LOG_RERUN_VALUES if name in columns), match.end()


def sql_values(text):
    """Split a VALUES list into its values, keeping quoted commas, escapes and calls, and the rest after it."""
    values, current, quote, depth, index = [], '', None, 0, 0
    while index < len(text):
        char = text[index]
        if quote:
            current += char
            if char == '\\' and index + 1 < len(text):
                current += text[index + 1]
                index += 1
            elif char == quote:
                if text[index + 1:index + 2] == quote:
                    current += quote
                    index += 1
                else:
                    quote = None
        elif char in "'\"":
            quote = char
            current += char
        elif char == '(':
            depth += 1
            current += char
        elif char == ')' and depth:
            depth -= 1
            current += char
        elif char == ',' and not depth:
            values.append(current.strip())
            current = ''
        elif char == ')':
            values.append(current.strip())
            return values, text[index:]
        else:
            current += char
        index += 1
    raise ValueError('a VALUES list that does not end')


def without_rerun_values(row):
    """A journal row with the apply log values a rerun changes replaced, and the rest as received."""
    if 'message' in row:
        positions, _ = apply_log_positions(row['message'])
        detail = row.get('detail')
        if not positions or not detail:
            return row
        for position in positions:
            detail = re.sub(rf"\${position + 1} = '[^']*'", f'${position + 1} = {RERUN_VALUE}', detail)
        return {**row, 'detail': detail}
    statement = binascii.unhexlify(row['argumentHex']).decode('utf-8', errors='surrogateescape')
    positions, start = apply_log_positions(statement)
    if not positions or row['type'] == 'Prepare':
        return (row['type'], row['client'], row['argumentHex'])
    values, rest = sql_values(statement[start:])
    for position in positions:
        values[position] = RERUN_VALUE
    return (row['type'], row['client'], statement[:start] + ', '.join(values) + rest)


def comparable(path):
    """What a reading says, without the timestamps, thread numbers and run values a rerun changes."""
    rows = [json.loads(line) for line in path.read_text().splitlines()]
    return [without_rerun_values(row) for row in rows]


CONTRACT_VARIANTS = ('', 'destructive-', 'exclusion-wide-', 'exclusion-narrow-', 'initial-v1-', 'tag-v2-', 'tag-v3-', 'drift-',
                     'documented-exclusion-wide-', 'documented-exclusion-narrow-', 'documented-drift-')
OPERATION_ORDER = {'observe': 0, 'plan': 1, 'stale-apply': 2}


def contract_readings(engine):
    """The readings that witness each operation of the diagnostic contract.

    A runner Plan also validates its saved plan, so the validation and the
    runner Plan journals witness Plan; the refused stale Apply witnesses its
    own permission. The allowed Apply is not a diagnostic and grants nothing.
    """
    readings = []
    for variant in CONTRACT_VARIANTS:
        readings += [(f'{engine}-schema-{variant}observe.jsonl', 'observe'), (f'{engine}-schema-{variant}plan.jsonl', 'plan')]
    for stem in ('', 'documented-'):
        readings += [(f'{engine}-schema-{stem}drift-validate-plan.jsonl', 'plan'),
                     (f'{engine}-schema-{stem}drift-stale-apply.jsonl', 'stale-apply')]
    if engine == 'mysql':
        readings += [('mysql-schema-lock-45-plan.jsonl', 'plan'), ('mysql-schema-lock-60-plan.jsonl', 'plan')]
    for stem, _, server in added_lines(engine):
        readings += [(f'{stem}-schema-{name}.jsonl', operation) for name, operation in line_witnesses(server)]
    return readings


def parameter_detail(detail):
    """A statement's bound parameters as the contract spells them.

    PostgreSQL 17 logs them as "Parameters: ...", and 16 and 15 log the same
    detail as "parameters: ...". The audit's postgresParameterDetail rewrites
    that one prefix the same way, so a reading on 16 or 15 witnesses the same
    declarations.
    """
    if detail.startswith('parameters: '):
        return 'Parameters: ' + detail[len('parameters: '):]
    return detail


def received(engine, path):
    """Each statement a reading shows the server receiving, as the audit reads it."""
    for line in path.read_text().splitlines():
        row = json.loads(line)
        if engine == 'postgresql':
            message = row['message']
            if message.startswith('statement: '):
                sql = message[len('statement: '):]
            elif message.startswith('execute ') and ': ' in message:
                sql = message.split(': ', 1)[1]
            else:
                sql = row.get('statement', '')
            if sql:
                yield 'query', sql, parameter_detail(row.get('detail', ''))
        elif row['type'] in ('Query', 'Prepare', 'Execute'):
            sql = binascii.unhexlify(row['argumentHex']).decode()
            # MariaDB also names the database as an identifier, in SHOW CREATE
            # TABLE `ptah_audit_schema`.`e2e_widgets`.
            sql = sql.replace(f"'{DATABASE}'", "'{{database}}'").replace(f'`{DATABASE}`', '`{{database}}`')
            yield row['type'], sql, ''


def contract(readings, ptah_commit, scope):
    """The diagnostic contract the readings witness: every statement, and the operations that sent it."""
    order, operations = [], {}
    for engine in ('postgresql', 'mysql'):
        for name, operation in contract_readings(engine):
            for command, sql, parameters in received(engine, Path(readings) / name):
                key = (engine, command, sql, parameters)
                if key not in operations:
                    operations[key] = set()
                    order.append(key)
                operations[key].add(operation)
    return {'schemaVersion': 1, 'ptahCommit': ptah_commit, 'scope': scope,
            'statements': [{'engine': engine, 'operations': sorted(operations[key], key=OPERATION_ORDER.get),
                            'command': command, 'statement': sql, 'parameters': parameters}
                           for key in order for engine, command, sql, parameters in [key]]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--context')
    parser.add_argument('--executor-image')
    parser.add_argument('--engine', choices=sorted(SERVERS), action='append')
    parser.add_argument('--out', required=True, help='directory the readings are written to')
    parser.add_argument('--part', choices=('all', 'schema', 'migrations'), default='all')
    parser.add_argument('--postgresql-line', help='capture an added PostgreSQL line from support/databases.json, such as 18')
    parser.add_argument('--mysql-line', help='capture an added MySQL line from support/databases.json, such as 9.7')
    parser.add_argument('--mariadb-line', help='capture an added MariaDB line from support/databases.json, such as 12.3')
    parser.add_argument('--compare', action='store_true',
                        help='compare every reading with the checked-in one instead of only writing it')
    parser.add_argument('--contract', help='instead of capturing, write the diagnostic contract the readings in --out witness')
    parser.add_argument('--ptah-commit', help='the Ptah commit the readings were taken with, for --contract')
    args = parser.parse_args()
    if args.contract:
        if not args.ptah_commit:
            parser.error('--contract needs --ptah-commit')
        scope = json.loads((ROOT / 'test/e2e/schema-sql-contract.json').read_text())['scope']
        Path(args.contract).write_text(json.dumps(contract(args.out, args.ptah_commit, scope), indent=2) + '\n')
        return
    if not args.context or not args.executor_image:
        parser.error('a capture needs --context and --executor-image')
    if args.context in ('default', 'orbstack'):
        parser.error('name an explicit remote Docker context')
    # Their default handlers end the process without running a finally block,
    # so a closed terminal or a canceled job would leave everything behind.
    for number in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(number, signal.default_int_handler)
    out = Path(args.out).resolve()
    out.mkdir(parents=True, exist_ok=True)
    results = {}
    lines = []
    for engine, server, release in (('postgresql', 'postgresql', args.postgresql_line), ('mysql', 'mysql', args.mysql_line),
                                    ('mysql', 'mariadb', args.mariadb_line)):
        if not release:
            continue
        declared = {stem: image for stem, image, _ in added_lines(engine)}
        stem = f'{server}-{release}'
        if stem not in declared:
            parser.error(f'support/databases.json adds no {server} line {release}')
        lines.append((engine, server, stem, declared[stem]))
    with tempfile.TemporaryDirectory(prefix='ptah-sql-readings-') as scratch:
        for engine, server, stem, image in lines:
            # A line of another server keeps the exclusion readings too, which
            # the stale-plan sequence does not take.
            results.update(capture_stale_plan(args.context, args.executor_image, engine, out, f'{stem}-schema-',
                                              server_image=image, server=server,
                                              keep={name for name, _ in LINE_WITNESSES}))
            if server in SERVER_WITNESSES:
                results.update(capture_exclusion_wide(args.context, args.executor_image, engine, out, f'{stem}-schema-',
                                                      server_image=image, server=server))
        for engine in () if lines else args.engine or sorted(SERVERS):
            if args.part in ('all', 'schema'):
                results.update(capture(args.context, args.executor_image, engine, out))
            if args.part in ('all', 'migrations'):
                results.update(capture_migrations(args.context, args.executor_image, engine, out, scratch))
    (out / 'capture.json').write_text(json.dumps({'executorImage': args.executor_image, 'readings': results}, indent=2) + '\n')
    mismatched = 0
    for name, result in sorted(results.items()):
        line = f"{name}: exit {result['exitCode']}, {result['records']} records"
        if args.compare and result['records'] is not None:
            recorded = ROOT / 'testdata/e2e/readings' / name
            same = recorded.is_file() and comparable(recorded) == comparable(out / name)
            mismatched += not same
            line += ', matches the checked-in reading' if same else ', DIFFERS from the checked-in reading'
        print(line)
    sys.exit(1 if mismatched else 0)


if __name__ == '__main__':
    main()
