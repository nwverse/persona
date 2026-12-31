"""Compare runtime authorities without mirroring their declarations in CI."""
from collections import Counter, defaultdict
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import ratchet_base
from ui_governance import parity
from ui_governance.lexical import ID, closing_tokens, literal, object_fields, source_without_comments, tokens


ROOT = ratchet_base.source_root()
SETTINGS = "web/src/views/settings-v2/registry.ts"
COMPAT = "web/src/lib/settings/compat-routes.ts"
PROJECTIONS = parity.CATALOG + "testdata/public_projections.golden"
NEW_PROJECTIONS = parity.CATALOG_NEW_DIR + "testdata/public_projections.golden"


def projections_path(files):
    if NEW_PROJECTIONS in files:
        return NEW_PROJECTIONS
    return PROJECTIONS


def same(label, actual, expected):
    if actual != expected:
        raise ValueError(f"{label}: missing {sorted(expected - actual)}, unexpected {sorted(actual - expected)}")


def placements(files):
    """Use the public Go builder or generated catalog for membership and its tested projections for effective defaults."""
    if parity.has_generated_catalog(files):
        sources = {parity.CATALOG_GEN: files[parity.CATALOG_GEN]}
    else:
        sources = {path: source_without_comments(text) for path, text in files.items() if parity.catalog_source(path)}
    pairs = parity.catalog_pairs(sources)
    policies = defaultdict(dict)
    for line in files[projections_path(files)].splitlines():
        scope, region, *entries = line.split()
        for item in entries:
            entry, visibility = item.split("=")
            policies[region, entry][scope] = visibility
    same("public recommendation vs Go projections", set(policies), pairs)
    expected = {(key.region, key.entry_id, f"{key.host}:{key.form_factor}", value.default_visibility)
                for key, value in parity.server_projection(sources).items() if value.supported}
    projected = {(region, entry, scope, visibility) for (region, entry), policy in policies.items()
                 if region.startswith("core/") for scope, visibility in policy.items()}
    same("scoped Core defaults vs Go projections", projected, expected)
    return policies


def categories(sources):
    text, compat = sources[SETTINGS], sources[COMPAT]
    rows = parity.body(r"\bconst\s+V2_CATEGORIES\b[^=]*=\s*\[", text)
    names = [parity.required(r"\bid\s*:\s*" + ID, row) for row in parity.parts(rows)]
    groups = parity.body(r"\bconst\s+SETTINGS_CATEGORY_GROUPS\b[^=]*=\s*\{", compat)
    registered = [name for _, group in parity.blocks(r":\s*\[", groups) for name in re.findall(ID, group)]
    if len(names) != len(set(names)) or len(registered) != len(set(registered)):
        raise ValueError("duplicate SettingsV2 category")
    same("V2_CATEGORIES vs SETTINGS_CATEGORY_GROUPS", set(names), set(registered))
    index = int(parity.required(r"\?\?\s*V2_CATEGORIES\s*\[\s*(\d+)\s*\]", text))
    fallback = parity.required(r"\broute\s*\?\?\s*\{\s*category\s*:\s*" + ID, compat)
    if names[index] != fallback or fallback != "general":
        raise ValueError("SettingsV2 default category must stay general")


def navigation(text):
    words = [match[0] for match in tokens(text)]
    required = {"core/navigation.sidebar-pages": "pages", "core/overview.cards-and-sections": "overview"}
    for _, fields in object_fields(words, closing_tokens(words), {"id", "owner", "field"}):
        region = literal(fields.get("id", []))
        if region in required:
            if literal(fields.get("owner", [])) != "navigation" or literal(fields.get("field", [])) != required[region]:
                raise ValueError(f"{region}: keep navigation ownership of {required[region]}")
            del required[region]
    if required:
        raise ValueError(f"missing navigation declarations: {sorted(required)}")


def web_references(data):
    if b"ui-governance" not in data:
        return Counter()
    text = source_without_comments(data.decode("utf-8", "replace"))
    return Counter(re.findall(r"spec/ui-governance\b(?:/[\w./-]*)?", text))


def check_web(root):
    for path in (root / "web/src").rglob("*"):
        if path.is_file() and web_references(path.read_bytes()):
            raise ValueError(f"{path}: build-time UI governance data cannot enter Web")


def check(root=ROOT):
    sources = {}
    if (root / parity.CATALOG_GEN).is_file():
        sources[parity.CATALOG_GEN] = (root / parity.CATALOG_GEN).read_text(encoding="utf-8")
    if (root / parity.CATALOG).is_dir():
        for file in (root / parity.CATALOG).glob("recommendation*.go"):
            rel = str(file.relative_to(root))
            if parity.catalog_source(rel):
                sources[rel] = file.read_text(encoding="utf-8")
    proj = NEW_PROJECTIONS if (root / NEW_PROJECTIONS).is_file() else PROJECTIONS
    for path in (SETTINGS, COMPAT, proj, parity.WEB):
        sources[path] = (root / path).read_text(encoding="utf-8")
    placements(sources)
    categories({path: source_without_comments(sources[path]) for path in (SETTINGS, COMPAT)})
    navigation(sources[parity.WEB])
    check_web(root)


if __name__ == "__main__":
    try:
        check()
    except (OSError, ValueError, KeyError, IndexError, re.error) as error:
        sys.exit(f"UI governance: {error}")
    print("UI governance: registry matches Core sources")
