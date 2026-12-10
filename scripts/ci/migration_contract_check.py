#!/usr/bin/env python3
"""Fail when a SQL migration introduces destructive / contract DDL that breaks N-1 compatibility.

Blue-green cutover and rolling upgrades run the previous release (N-1) alongside the new schema until
traffic switches cleanly. Every migration under server/internal/db/migrations/{hub,manager} must therefore
be expand-only:

- No DROP TABLE (except temporary tables created in the same migration)
- No TRUNCATE TABLE
- No DROP COLUMN
- No ALTER COLUMN ... TYPE
- No RENAME TABLE or RENAME COLUMN
- No ALTER TABLE ... ADD COLUMN ... NOT NULL without a DEFAULT (GENERATED columns are allowed)
- No ALTER TABLE ... ALTER COLUMN ... SET NOT NULL unless the column already has a DEFAULT or sets one
  in the same migration
- No dropping a PRIMARY KEY constraint
- No narrowing an existing CHECK (col IN (...)) constraint by removing previously allowed values

Gap rules, for migrations above GAP_RULES_AFTER only (they cover forms the rules above do not see), on tables N-1
already has (a table a gap-checked migration creates is exempt):

- No ADD CONSTRAINT ... UNIQUE / FOREIGN KEY / EXCLUDE, and no new CHECK (ALTER TABLE, or ADD COLUMN ... CHECK)
- No CREATE UNIQUE INDEX, CREATE TRIGGER, CREATE OR REPLACE FUNCTION/PROCEDURE, DROP FUNCTION/TRIGGER
- No DELETE FROM, and no UPDATE of a column the same migration did not add (data backfills)

Five historical migrations that predate this guard are frozen in HISTORICAL_ALLOWLIST and never grow.
Combined with scripts/ci/migration_freeze.py (or --base here), existing migrations cannot be edited or
deleted retroactively.
"""
import argparse
import os
from pathlib import Path
import re
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import migration_freeze  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
SETS = ("hub", "manager")
MIGRATIONS = "server/internal/db/migrations"
VERSION = re.compile(r"^([0-9]+)_")

# The gap rules (below) apply to migrations whose version is above this one: the last migration on main when they
# were introduced. Those before it have shipped and stay as they are (the allowlist never grows). It may be raised,
# never lowered: --base checks that (check_watermark). Mirrored in server/internal/db/migration_contract.go
# (migrationGapRulesAfter); test_migration_contract_check.py keeps the two equal.
GAP_RULES_AFTER = 20261209163043


# Historical migrations predating expand-only enforcement. Never add new entries here.
HISTORICAL_ALLOWLIST = frozenset({
    "hub/0091_phone_tools_device.sql",
    "manager/0471_inbox_json.sql",
    "manager/0551_usage_by_agent.sql",
    "manager/20261126153844_usage_by_dir.sql",
    "manager/20261130121000_todo_topology.sql",
})

TABLE_NAME = r'((?:"[^"]+"|[A-Za-z_][A-Za-z0-9_]*)(?:\.(?:"[^"]+"|[A-Za-z_][A-Za-z0-9_]*))?)'
IDENT_RE = r'("[^"]+"|[A-Za-z_][A-Za-z0-9_$]*)'
TABLE_CONSTRAINT_WORDS = ("constraint", "check", "primary", "unique", "foreign", "exclude", "like")

CREATE_TABLE_RE = re.compile(
    r"^\s*create\s+(?:(temporary|temp|unlogged)\s+)?table\s+(?:if\s+not\s+exists\s+)?" + TABLE_NAME + r"\s*\(",
    re.IGNORECASE,
)
DROP_TABLE_RE = re.compile(
    r"^\s*drop\s+table\s+(?:if\s+exists\s+)?(.*?)(?:\s+(?:cascade|restrict))?\s*$",
    re.IGNORECASE | re.DOTALL,
)
TRUNCATE_RE = re.compile(
    r"^\s*truncate\s+(?:table\s+)?(?:only\s+)?" + TABLE_NAME,
    re.IGNORECASE,
)
ALTER_TABLE_HEAD_RE = re.compile(
    r"^\s*alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?" + TABLE_NAME + r"\s+(.*)$",
    re.IGNORECASE | re.DOTALL,
)
DO_BLOCK_RE = re.compile(r"^\s*do\b", re.IGNORECASE)
CREATE_FUNC_RE = re.compile(r"^\s*create\s+(?:or\s+replace\s+)?(?:function|procedure)\b", re.IGNORECASE)
INLINE_CHECK_RE = re.compile(r"\b(?:constraint\s+" + IDENT_RE + r"\s+)?check\s*\(", re.IGNORECASE)
CHECK_IN_RE = re.compile(
    r"^\s*(?:\(\s*)*" + IDENT_RE + r"\s+in\s*\(([^)]*)\)\s*(?:\)\s*)*$",
    re.IGNORECASE | re.DOTALL,
)
STRING_LITERAL_RE = re.compile(r"'((?:[^']|'')*)'")

# Gap forms: constraints, unique indexes, triggers, function bodies and data backfills that can break an N-1 build on
# an EXISTING table. A table created by a migration the gap rules check is new to N-1 and exempt from them.
RE_CREATE_TRIGGER = re.compile(
    r"^\s*create\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+(?:\"[^\"]+\"|[A-Za-z_][A-Za-z0-9_$]*)\s+"
    r".*?\bon\s+(?:only\s+)?" + TABLE_NAME,
    re.IGNORECASE | re.DOTALL,
)
RE_CREATE_UNIQUE_INDEX = re.compile(
    r"^\s*create\s+unique\s+index\s+(?:concurrently\s+)?(?:if\s+not\s+exists\s+)?"
    r"(?:(?:\"[^\"]+\"|[A-Za-z_][A-Za-z0-9_$]*)\s+)?on\s+(?:only\s+)?" + TABLE_NAME,
    re.IGNORECASE,
)
RE_REPLACE_FUNCTION = re.compile(r"^\s*create\s+or\s+replace\s+(?:function|procedure)\b", re.IGNORECASE)
RE_DROP_FUNCTION_OR_TRIGGER = re.compile(r"^\s*drop\s+(?:function|procedure|trigger)\b", re.IGNORECASE)
RE_DELETE_FROM = re.compile(r"^\s*delete\s+from\s+(?:only\s+)?" + TABLE_NAME, re.IGNORECASE)
RE_UPDATE = re.compile(r"^\s*update\s+(?:only\s+)?" + TABLE_NAME + r"\s+set\s+(.*)$", re.IGNORECASE | re.DOTALL)
RE_UPDATE_CLAUSE_END = re.compile(r"\b(?:where|from|returning)\b", re.IGNORECASE)
RE_ASSIGN_COLUMN = re.compile(r"^\s*" + IDENT_RE + r"\s*=", re.DOTALL)


def _ident(token):
    token = token.strip()
    if token.startswith('"') and token.endswith('"'):
        return token[1:-1].replace('""', '"')
    return token.lower()


def _bare(name):
    return _ident(name.split(".")[-1])


def _quote_end(text, start, quote):
    i, n = start + 1, len(text)
    while i < n:
        if text[i] == quote:
            if i + 1 < n and text[i + 1] == quote:
                i += 2
                continue
            return i + 1
        i += 1
    return n


def _dollar_tag(text, start):
    match = re.match(r"\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$", text[start:])
    return match.group(0) if match else None


def strip_comments(text):
    """Strip SQL -- and /* */ comments while preserving single/double quotes and dollar-quoted literals."""
    out, i, n = [], 0, len(text)
    while i < n:
        c = text[i]
        if text.startswith("--", i):
            end = text.find("\n", i)
            i = n if end < 0 else end
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            i = n if end < 0 else end + 2
            out.append(" ")
        elif c in ("'", '"'):
            end = _quote_end(text, i, c)
            out.append(text[i:end])
            i = end
        elif c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                end = n if end < 0 else end + len(tag)
                out.append(text[i:end])
                i = end
            else:
                out.append(c)
                i += 1
        else:
            out.append(c)
            i += 1
    return "".join(out)


def blank_quotes(text):
    """Replace single-quoted string literals with spaces of equal length."""
    out, i, n = [], 0, len(text)
    while i < n:
        if text[i] == "'":
            end = _quote_end(text, i, "'")
            out.append(" " * (end - i))
            i = end
        else:
            out.append(text[i])
            i += 1
    return "".join(out)


def split_statements(text):
    """Split SQL on top-level semicolons, preserving comments, quotes, and dollar-quoted blocks."""
    statements, current, i, n = [], [], 0, len(text)
    while i < n:
        c = text[i]
        if text.startswith("--", i):
            end = text.find("\n", i)
            end = n if end < 0 else end
            current.append(text[i:end])
            i = end
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            end = n if end < 0 else end + 2
            current.append(text[i:end])
            i = end
        elif c in ("'", '"'):
            end = _quote_end(text, i, c)
            current.append(text[i:end])
            i = end
        elif c == "$":
            tag = _dollar_tag(text, i)
            if tag:
                end = text.find(tag, i + len(tag))
                end = n if end < 0 else end + len(tag)
                current.append(text[i:end])
                i = end
            else:
                current.append(c)
                i += 1
        elif c == ";":
            stmt = "".join(current)
            if strip_comments(stmt).strip():
                statements.append(stmt)
            current = []
            i += 1
        else:
            current.append(c)
            i += 1
    tail = "".join(current)
    if strip_comments(tail).strip():
        statements.append(tail)
    return statements


def split_top(text):
    """Split comma-separated clauses at parenthesis depth 0 (comments already stripped)."""
    parts, current, depth, i, n = [], [], 0, 0, len(text)
    while i < n:
        c = text[i]
        if c in ("'", '"'):
            end = _quote_end(text, i, c)
            current.append(text[i:end])
            i = end
            continue
        if c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
        if c == "," and depth == 0:
            part = "".join(current).strip()
            if part:
                parts.append(part)
            current = []
        else:
            current.append(c)
        i += 1
    part = "".join(current).strip()
    if part:
        parts.append(part)
    return parts


def matching_paren(text, start):
    depth, i, n = 0, start, len(text)
    while i < n:
        c = text[i]
        if c in ("'", '"'):
            i = _quote_end(text, i, c)
            continue
        if c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
            if depth == 0:
                return i
        i += 1
    return -1


def _extract_dollar_bodies(code):
    """Return all dollar-quoted block interiors found in a DO statement."""
    bodies, i, n = [], 0, len(code)
    while i < n:
        c = code[i]
        if c in ("'", '"'):
            i = _quote_end(code, i, c)
            continue
        if c == "$":
            tag = _dollar_tag(code, i)
            if tag:
                end = code.find(tag, i + len(tag))
                if end >= 0:
                    bodies.append(code[i + len(tag):end])
                    i = end + len(tag)
                    continue
        i += 1
    return bodies


def _strip_plpgsql_wrappers(stmt):
    """Strip leading BEGIN / THEN / ELSE / LOOP keywords so DDL inside a DO block starts cleanly."""
    text = stmt.strip()
    while True:
        match = re.match(
            r"^(?:declare\b.*?\bbegin|begin|else|loop|end\s+if|end\s+loop|end\s+case|exception"
            r"|(?:if|elsif|elseif|case\b.*?\bwhen|when)\b.*?\bthen|(?:for|while)\b.*?\bloop)\s+",
            text,
            re.IGNORECASE | re.DOTALL,
        )
        if not match:
            return text
        text = text[match.end():].strip()


def _parse_check_in(expr):
    """If expr is `col IN ('a', 'b', ...)`, return (col, frozenset({'a', 'b', ...})), else None."""
    cleaned = expr.strip()
    match = CHECK_IN_RE.match(cleaned)
    if not match:
        return None
    col = _ident(match.group(1))
    values = frozenset(m.group(1).replace("''", "'") for m in STRING_LITERAL_RE.finditer(match.group(2)))
    if not values:
        return None
    return col, values


class _TableState:
    def __init__(self, name):
        self.name = name
        self.defaults = {}   # col -> bool (has DEFAULT or GENERATED)
        self.pk_names = {name + "_pkey"}
        self.check_ins = {}  # constraint_name -> (col, frozenset[str])
        self.fresh = False   # created by a migration the gap rules check: N-1 has never seen the table

    def default_check_name(self, col):
        base = "{0}_{1}_check".format(self.name, col)
        name, n = base, 1
        while name in self.check_ins:
            name = "{0}{1}".format(base, n)
            n += 1
        return name


class _ContractChecker:
    def __init__(self):
        self.tables = {}

    def _table(self, name):
        table = self.tables.get(name)
        if table is None:
            table = _TableState(name)
            self.tables[name] = table
        return table

    def check_file(self, part, name, sql):
        findings = []
        temp_tables = set()
        set_default_cols = set()
        deferred_set_not_null = []  # (table_name, col_name)
        dropped_checks = {}  # (table_name, cname) -> (col, values)
        dropped_checks_by_col = {}  # (table_name, col) -> values
        # The gap rules check this file only when its version is above GAP_RULES_AFTER.
        version = VERSION.match(name)
        gap = version is None or int(version.group(1)) > GAP_RULES_AFTER
        added_cols = set()  # (table_name, col) added by ADD COLUMN in this file: an UPDATE may set them

        def add(rule, detail):
            findings.append((part, name, rule, detail))

        def old_table(tname):
            """True when N-1 may already read tname: the gap rules apply and the table is not new in this chain."""
            table = self.tables.get(tname)
            return gap and (table is None or not table.fresh)

        def record_column(table, definition, check_not_null):
            match = re.match(r"^\s*" + IDENT_RE + r"\s+(.*)$", definition, re.DOTALL)
            if not match:
                return
            col, rest = _ident(match.group(1)), match.group(2)
            unquoted = blank_quotes(rest)
            has_default = re.search(r"\bdefault\b", unquoted, re.IGNORECASE) is not None
            has_generated = re.search(r"\bgenerated\s+always\s+as\s*\(", unquoted, re.IGNORECASE) is not None
            has_not_null = re.search(r"\bnot\s+null\b", unquoted, re.IGNORECASE) is not None
            table.defaults[col] = has_default or has_generated
            if check_not_null:
                added_cols.add((table.name, col))
                if gap and not table.fresh and INLINE_CHECK_RE.search(unquoted):
                    add("add_check_constraint",
                        "ALTER TABLE {0} ADD COLUMN {1} with a CHECK can reject N-1 writes".format(table.name, col))
            if check_not_null and has_not_null and not has_default and not has_generated:
                add(
                    "add_not_null_no_default",
                    "ALTER TABLE {0} ADD COLUMN {1} NOT NULL without DEFAULT breaks N-1 inserts".format(
                        table.name, col
                    ),
                )
            for chk in INLINE_CHECK_RE.finditer(unquoted):
                open_idx = chk.end() - 1
                close_idx = matching_paren(rest, open_idx)
                if close_idx > open_idx:
                    parsed = _parse_check_in(rest[open_idx + 1:close_idx])
                    if parsed:
                        cname = _ident(chk.group(1)) if chk.group(1) else table.default_check_name(col)
                        table.check_ins[cname] = parsed

        def handle_statement(raw_stmt):
            code = strip_comments(raw_stmt).strip()
            if gap and RE_REPLACE_FUNCTION.match(code):
                add("replace_function", "CREATE OR REPLACE FUNCTION changes behaviour N-1 depends on")
            if gap and RE_DROP_FUNCTION_OR_TRIGGER.match(code):
                add("drop_function_or_trigger", "DROP FUNCTION / TRIGGER removes behaviour N-1 depends on")
            if not code or CREATE_FUNC_RE.match(code):
                return
            if DO_BLOCK_RE.match(code):
                for body in _extract_dollar_bodies(code):
                    for inner in split_statements(body):
                        cleaned = _strip_plpgsql_wrappers(strip_comments(inner))
                        if cleaned:
                            handle_statement(cleaned)
                return

            create = CREATE_TABLE_RE.match(code)
            if create:
                qualifier = (create.group(1) or "").lower()
                tname = _bare(create.group(2))
                if qualifier in ("temp", "temporary"):
                    temp_tables.add(tname)
                is_new = tname not in self.tables
                table = self._table(tname)
                if gap and is_new:
                    table.fresh = True
                open_idx = code.find("(", create.end() - 1)
                close_idx = matching_paren(code, open_idx) if open_idx >= 0 else -1
                if close_idx > open_idx:
                    for item in split_top(code[open_idx + 1:close_idx]):
                        first = re.match(r"([A-Za-z_]*)", item).group(1).lower()
                        if first in TABLE_CONSTRAINT_WORDS:
                            pk = re.match(r"constraint\s+" + IDENT_RE + r"\s+primary\s+key\b", item, re.IGNORECASE)
                            if pk:
                                table.pk_names.add(_ident(pk.group(1)))
                            chk = re.match(r"(?:constraint\s+" + IDENT_RE + r"\s+)?check\s*\(", item, re.IGNORECASE)
                            if chk:
                                op = chk.end() - 1
                                cl = matching_paren(item, op)
                                if cl > op:
                                    parsed = _parse_check_in(item[op + 1:cl])
                                    if parsed:
                                        cname = _ident(chk.group(1)) if chk.group(1) else table.default_check_name(parsed[0])
                                        table.check_ins[cname] = parsed
                        else:
                            record_column(table, item, check_not_null=False)
                return

            trigger = RE_CREATE_TRIGGER.match(code)
            if trigger and old_table(_bare(trigger.group(1))):
                add("create_trigger", "CREATE TRIGGER on {0} changes writes N-1 makes".format(_bare(trigger.group(1))))
                return
            unique_index = RE_CREATE_UNIQUE_INDEX.match(code)
            if unique_index and old_table(_bare(unique_index.group(1))):
                add("create_unique_index",
                    "CREATE UNIQUE INDEX on {0} can reject N-1 writes".format(_bare(unique_index.group(1))))
                return
            delete = RE_DELETE_FROM.match(code)
            if delete:
                if old_table(_bare(delete.group(1))):
                    add("data_delete", "DELETE FROM {0} removes rows N-1 reads".format(_bare(delete.group(1))))
                return
            update = RE_UPDATE.match(code)
            if update:
                upd_table = _bare(update.group(1))
                clause = update.group(2)
                end = RE_UPDATE_CLAUSE_END.search(blank_quotes(clause))
                if end:
                    clause = clause[:end.start()]
                for part_ in split_top(clause):
                    assign = RE_ASSIGN_COLUMN.match(part_)
                    if not assign:
                        if gap:
                            add("data_update", "UPDATE {0} has an assignment that cannot be checked".format(upd_table))
                        continue
                    col = _ident(assign.group(1))
                    if old_table(upd_table) and (upd_table, col) not in added_cols:
                        add("data_update",
                            "UPDATE {0} SET {1} rewrites a column N-1 reads".format(upd_table, col))
                return

            drop = DROP_TABLE_RE.match(code)
            if drop:
                for raw_target in drop.group(1).split(","):
                    target = raw_target.strip()
                    if not target:
                        continue
                    tname = _bare(target)
                    if tname not in temp_tables:
                        add("drop_table", "DROP TABLE {0} breaks N-1 queries".format(tname))
                    self.tables.pop(tname, None)
                return

            trunc = TRUNCATE_RE.match(code)
            if trunc:
                add("truncate_table", "TRUNCATE {0} destroys live data read by N-1".format(_bare(trunc.group(1))))
                return

            alter = ALTER_TABLE_HEAD_RE.match(code)
            if not alter:
                return
            tname = _bare(alter.group(1))
            table = self._table(tname)
            for action in split_top(alter.group(2)):
                unquoted = blank_quotes(action)
                # RENAME TABLE
                m = re.match(r"^rename\s+to\s+(" + TABLE_NAME + r")\s*$", action, re.IGNORECASE)
                if m:
                    new_name = _bare(m.group(1))
                    add("rename_table", "ALTER TABLE {0} RENAME TO {1} breaks N-1 queries".format(tname, new_name))
                    self.tables.pop(tname, None)
                    table.name = new_name
                    self.tables[new_name] = table
                    tname = new_name
                    continue
                # RENAME CONSTRAINT (allowed, not a column rename)
                m = re.match(r"^rename\s+constraint\s+" + IDENT_RE + r"\s+to\s+" + IDENT_RE + r"\s*$", action, re.IGNORECASE)
                if m:
                    old_c, new_c = _ident(m.group(1)), _ident(m.group(2))
                    if old_c in table.check_ins:
                        table.check_ins[new_c] = table.check_ins.pop(old_c)
                    if old_c in table.pk_names:
                        table.pk_names.discard(old_c)
                        table.pk_names.add(new_c)
                    continue
                # RENAME COLUMN
                m = re.match(r"^rename\s+(?:column\s+)?" + IDENT_RE + r"\s+to\s+" + IDENT_RE + r"\s*$", action, re.IGNORECASE)
                if m:
                    old_col, new_col = _ident(m.group(1)), _ident(m.group(2))
                    add(
                        "rename_column",
                        "ALTER TABLE {0} RENAME COLUMN {1} TO {2} breaks N-1 queries".format(tname, old_col, new_col),
                    )
                    if old_col in table.defaults:
                        table.defaults[new_col] = table.defaults.pop(old_col)
                    continue
                # DROP CONSTRAINT
                m = re.match(r"^drop\s+constraint\s+(?:if\s+exists\s+)?" + IDENT_RE, action, re.IGNORECASE)
                if m:
                    cname = _ident(m.group(1))
                    if cname.endswith("_pkey") or cname in table.pk_names:
                        add(
                            "drop_primary_key",
                            "ALTER TABLE {0} DROP CONSTRAINT {1} changes primary key assumptions for N-1".format(
                                tname, cname
                            ),
                        )
                    prev = table.check_ins.pop(cname, None)
                    if prev is not None:
                        dropped_checks[(tname, cname)] = prev
                        dropped_checks_by_col[(tname, prev[0])] = prev[1]
                    continue
                # DROP COLUMN
                m = re.match(r"^drop\s+(?:column\s+)?(?:if\s+exists\s+)?" + IDENT_RE, action, re.IGNORECASE)
                if m and m.group(1).lower() not in ("constraint", "default"):
                    col = _ident(m.group(1))
                    add("drop_column", "ALTER TABLE {0} DROP COLUMN {1} breaks N-1 queries".format(tname, col))
                    table.defaults.pop(col, None)
                    continue
                # ALTER COLUMN ... TYPE
                m = re.match(
                    r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+(?:set\s+data\s+)?type\b",
                    unquoted,
                    re.IGNORECASE,
                )
                if m:
                    col = _ident(m.group(1))
                    add(
                        "alter_column_type",
                        "ALTER TABLE {0} ALTER COLUMN {1} TYPE rewrites column type and breaks N-1".format(tname, col),
                    )
                    continue
                # ALTER COLUMN ... SET DEFAULT
                m = re.match(r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+set\s+default\b", unquoted, re.IGNORECASE)
                if m:
                    col = _ident(m.group(1))
                    table.defaults[col] = True
                    set_default_cols.add((tname, col))
                    continue
                # ALTER COLUMN ... DROP DEFAULT
                m = re.match(r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+drop\s+default\b", unquoted, re.IGNORECASE)
                if m:
                    col = _ident(m.group(1))
                    table.defaults[col] = False
                    set_default_cols.discard((tname, col))
                    continue
                # ALTER COLUMN ... SET NOT NULL
                m = re.match(r"^alter\s+(?:column\s+)?" + IDENT_RE + r"\s+set\s+not\s+null\b", unquoted, re.IGNORECASE)
                if m:
                    col = _ident(m.group(1))
                    if tname not in temp_tables:
                        deferred_set_not_null.append((tname, col))
                    continue
                # ADD [CONSTRAINT name] CHECK (...)
                m = re.match(r"^add\s+(?:constraint\s+" + IDENT_RE + r"\s+)?check\s*\(", action, re.IGNORECASE)
                if m:
                    if old_table(tname):
                        add("add_check_constraint", "ALTER TABLE {0} ADD CHECK can reject N-1 writes".format(tname))
                    op = m.end() - 1
                    cl = matching_paren(action, op)
                    if cl > op:
                        parsed = _parse_check_in(action[op + 1:cl])
                        if parsed:
                            col, new_vals = parsed
                            cname = _ident(m.group(1)) if m.group(1) else table.default_check_name(col)
                            prev_entry = dropped_checks.get((tname, cname))
                            prev_vals = prev_entry[1] if prev_entry else dropped_checks_by_col.get((tname, col))
                            if prev_vals:
                                removed = sorted(prev_vals - new_vals)
                                if removed:
                                    add(
                                        "narrow_check_constraint",
                                        "ALTER TABLE {0} narrows CHECK on {1} (removed {2}) which breaks N-1 writes".format(
                                            tname, col, ", ".join(repr(v) for v in removed)
                                        ),
                                    )
                            table.check_ins[cname] = (col, new_vals)
                    continue
                # ADD CONSTRAINT / PRIMARY KEY / UNIQUE / FOREIGN KEY / EXCLUDE
                m = re.match(r"^add\s+(?:constraint\s+" + IDENT_RE + r"\s+)?primary\s+key\b", action, re.IGNORECASE)
                if m:
                    if m.group(1):
                        table.pk_names.add(_ident(m.group(1)))
                    continue
                if re.match(r"^add\s+(?:constraint|unique|foreign|exclude)\b", unquoted, re.IGNORECASE):
                    if old_table(tname):
                        add("add_constraint_unique_fk_exclude",
                            "ALTER TABLE {0} {1} can reject N-1 writes".format(tname, " ".join(action.split()[:4])))
                    continue
                # ADD [COLUMN] [IF NOT EXISTS] <col def>
                m = re.match(r"^add\s+(?:column\s+)?(?:if\s+not\s+exists\s+)?(.*)$", action, re.IGNORECASE | re.DOTALL)
                if m:
                    record_column(table, m.group(1), check_not_null=True)

        for stmt in split_statements(sql):
            handle_statement(stmt)

        for tname, col in deferred_set_not_null:
            if (tname, col) not in set_default_cols and not self._table(tname).defaults.get(col, False):
                add(
                    "set_not_null_no_default",
                    "ALTER TABLE {0} ALTER COLUMN {1} SET NOT NULL without DEFAULT breaks N-1 inserts".format(
                        tname, col
                    ),
                )

        # A table is new to N-1 only in the migration that creates it. Freshness must not outlive this file: a later
        # migration altering the table is checked as an ALTER of an existing table (it may have shipped by then).
        for table in self.tables.values():
            table.fresh = False

        if "{0}/{1}".format(part, name) in HISTORICAL_ALLOWLIST:
            return []
        return findings


def migration_files(root, part):
    folder = Path(root) / MIGRATIONS / part
    if not folder.is_dir():
        return []
    files = [p for p in folder.iterdir() if p.suffix == ".sql" and VERSION.match(p.name)]
    return sorted(files, key=lambda p: (int(VERSION.match(p.name).group(1)), p.name))


def check_sql_files(part, files):
    """Check an ordered list of (filename, sql_text) for one migration part."""
    checker = _ContractChecker()
    violations = []
    for name, sql in files:
        violations.extend(checker.check_file(part, name, sql))
    return violations


def format_violation(part, name, rule, detail):
    return "migration contract: {0}/{1} [{2}]: {3}".format(part, name, rule, detail)


# Migrations at or below GAP_RULES_AFTER (both sets) are the grandfathered set. Their count is fixed here, so a file
# added with an old-looking version fails without a base; the base checks below name the same files.
GRANDFATHERED_COUNT = 315


def _version(name):
    match = VERSION.match(name)
    return int(match.group(1)) if match else None


def watermark_problem(previous, previous_newest, current):
    """Why GAP_RULES_AFTER may not change from the base's value to current, or None.

    It may not fall. It may rise only to a version a migration already on the base reaches: those migrations have
    shipped, and a raise past them would exempt unreleased ones. previous is None when the base predates the watermark.
    """
    if previous is None or current == previous:
        return None
    if current < previous:
        return "lowered from {0} to {1}; it may only rise".format(previous, current)
    if current > previous_newest:
        return ("raised to {0}, past the newest migration on the base ({1}): only shipped migrations "
                "may be grandfathered").format(current, previous_newest)
    return None


def unshipped_below_watermark(keys):
    """Migration keys (part/name) not on the base whose version is not above GAP_RULES_AFTER."""
    return sorted(key for key in keys if _version(key.rsplit("/", 1)[1]) is None
                  or _version(key.rsplit("/", 1)[1]) <= GAP_RULES_AFTER)


def grandfathered_count_problem(count):
    if count != GRANDFATHERED_COUNT:
        return ("{0} migrations at or below GAP_RULES_AFTER, expected {1}: a new migration must sort above "
                "the watermark").format(count, GRANDFATHERED_COUNT)
    return None


def base_tip(root, base=None):
    """The commit at the tip of the base ref (--base, else CI_BASE_SHA, else the default branch)."""
    ref = base or os.environ.get("CI_BASE_SHA") or migration_freeze._default_ref(root)
    if not ref:
        raise migration_freeze.FreezeError(
            "migration contract: no base commit (set CI_BASE_SHA, pass --base, or fetch origin)")
    return migration_freeze._git(
        root, ["rev-parse", "--verify", "--end-of-options", ref + "^{commit}"]).stdout.decode().strip()


def migration_keys_at(root, commit):
    """part/name for every migration file in commit's tree."""
    raw = migration_freeze._git(root, ["ls-tree", "-r", "-z", "--name-only", commit, "--",
                                       *("{0}/{1}".format(MIGRATIONS, part) for part in SETS)]).stdout
    keys = set()
    prefix = MIGRATIONS + "/"
    for path in raw.decode("utf-8", "surrogateescape").split("\0"):
        if path.startswith(prefix) and path.endswith(".sql") and VERSION.match(path.rsplit("/", 1)[1]):
            keys.add(path[len(prefix):])
    return keys


def check(root=ROOT, base=None):
    """Return formatted violation strings across hub and manager migrations.

    With base (a commit, from base_tip), also checks: no existing migration on it was edited or deleted, the watermark
    did not fall or rise past the base's migrations, and every migration the base does not have sorts above the watermark.
    """
    root = Path(root)
    violations = []
    current = {}
    for part in SETS:
        files = migration_files(root, part)
        current.update({"{0}/{1}".format(part, p.name): p for p in files})
        for item in check_sql_files(part, [(p.name, p.read_text(encoding="utf-8")) for p in files]):
            violations.append(format_violation(*item))
    count = sum(1 for key in current if _version(key.rsplit("/", 1)[1]) <= GAP_RULES_AFTER)
    problem = grandfathered_count_problem(count)
    if problem:
        violations.append(format_violation("watermark", "migration_contract_check.py", "grandfathered_count", problem))
    if base is not None:
        _, _, freeze_violations = migration_freeze.check(root, base=base)
        violations.extend(freeze_violations)
        base_keys = migration_keys_at(root, base)
        previous = base_watermark(root, base)
        newest = max((_version(key.rsplit("/", 1)[1]) for key in base_keys), default=0)
        problem = watermark_problem(previous, newest, GAP_RULES_AFTER)
        if problem:
            violations.append(format_violation("watermark", "migration_contract_check.py", "gap_watermark", problem))
        for key in unshipped_below_watermark(set(current) - base_keys):
            violations.append(format_violation(
                "watermark", key, "unshipped_below_watermark",
                "a migration not on the base must be named above GAP_RULES_AFTER ({0})".format(GAP_RULES_AFTER)))
    return violations


def base_watermark(root, base):
    """GAP_RULES_AFTER as committed at base, or None when base does not have it yet."""
    try:
        text = subprocess.run(
            ["git", "-C", str(root), "show", "{0}:scripts/ci/migration_contract_check.py".format(base)],
            capture_output=True, text=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return None
    match = re.search(r"^GAP_RULES_AFTER = (\d+)$", text, re.MULTILINE)
    return int(match.group(1)) if match else None


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=str(ROOT), help="repository root (default: this checkout)")
    parser.add_argument("--base", help="base ref (default: CI_BASE_SHA, else origin/HEAD, else origin/main)")
    args = parser.parse_args(argv)
    try:
        violations = check(args.root, base=base_tip(args.root, args.base))
    except migration_freeze.FreezeError as error:
        print(error, file=sys.stderr)
        return 2
    if violations:
        print("\n".join(violations), file=sys.stderr)
        return 1
    total = sum(len(migration_files(args.root, part)) for part in SETS)
    print("migration contract: {0} migration(s) verified expand-only (historical allowlist: {1})".format(
        total, len(HISTORICAL_ALLOWLIST)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
