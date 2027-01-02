"""Read-only guard for the explicit cross-client mapping between attention and needs-you shared cases.

Validates:
- spec/fixtures/attention/cases.json and spec/fixtures/needs-you/cases.json parse cleanly at version 1;
- every one of the 18 needs-you cases has zero known_differences;
- real expected fields in both case files exhibit the intentional cross-client divergences documented
  in spec/fixtures/attention/README.md;
- spec/fixtures/counts/surfaces.json preserves the documented D1/D2/D11 decisions and attention test
  references for web.agents_unscoped, web.agents_scoped, desktop.dock, and server.link;
- every repository file path referenced in the new mapping section of spec/fixtures/attention/README.md
  exists on disk.

Run:
    python3 -B scripts/test/test_attention_needs_you_mapping.py
"""

import json
from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts/ci"))
import check_fast_map  # noqa: E402
ATTENTION_README = ROOT / "spec/fixtures/attention/README.md"
ATTENTION_CASES = ROOT / "spec/fixtures/attention/cases.json"
NEEDS_YOU_CASES = ROOT / "spec/fixtures/needs-you/cases.json"
SURFACES_JSON = ROOT / "spec/fixtures/counts/surfaces.json"

MAPPING_HEADING = "## Cross-client mapping to spec/fixtures/needs-you"

REPO_TOP_DIRS = (
    "android",
    "apple",
    "deploy",
    "desktop",
    "docs",
    "harmony",
    "integrations",
    "native",
    "schema",
    "scripts",
    "sdk",
    "server",
    "site",
    "spec",
    "web",
)
BACKTICK_TOKEN = re.compile(r"`([^`\s]+)`")


def load_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


def index_cases(doc):
    cases = doc["cases"]
    by_name = {}
    for case in cases:
        name = case["name"]
        if name in by_name:
            raise AssertionError(f"duplicate case name: {name}")
        by_name[name] = case
    return by_name


def extract_mapping_section(text):
    lines = text.splitlines()
    try:
        start = lines.index(MAPPING_HEADING)
    except ValueError as exc:
        raise AssertionError(f"missing heading: {MAPPING_HEADING}") from exc
    end = len(lines)
    for idx in range(start + 1, len(lines)):
        if lines[idx].startswith("## "):
            end = idx
            break
    return "\n".join(lines[start:end])


def referenced_repo_paths(section_text):
    paths = []
    for token in BACKTICK_TOKEN.findall(section_text):
        cleaned = token.split("#", 1)[0].rstrip(".,;:")
        if "/" not in cleaned:
            continue
        top = cleaned.split("/", 1)[0]
        if top not in REPO_TOP_DIRS:
            continue
        paths.append(cleaned)
    return sorted(set(paths))


def missing_repo_paths(section_text, root=ROOT):
    return [path for path in referenced_repo_paths(section_text) if not (root / path).exists()]


def known_difference_violations(needs_you_doc):
    violations = []
    for case in needs_you_doc["cases"]:
        kd = case.get("known_differences")
        if kd:
            violations.append(f"{case['name']}: {sorted(kd.keys())}")
    return violations


class AttentionNeedsYouMappingTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.attention_doc = load_json(ATTENTION_CASES)
        cls.needs_you_doc = load_json(NEEDS_YOU_CASES)
        cls.surfaces_doc = load_json(SURFACES_JSON)
        cls.attention_by_name = index_cases(cls.attention_doc)
        cls.needs_you_by_name = index_cases(cls.needs_you_doc)
        cls.surfaces_by_id = {
            f"{row['client']}.{row['surface']}": row for row in cls.surfaces_doc["surfaces"]
        }
        cls.mapping_section = extract_mapping_section(ATTENTION_README.read_text(encoding="utf-8"))

    def test_case_files_parse_and_needs_you_has_zero_known_differences(self):
        self.assertEqual(self.attention_doc.get("version"), 1)
        self.assertEqual(self.needs_you_doc.get("version"), 1)
        self.assertGreaterEqual(len(self.attention_doc["cases"]), 6)
        self.assertEqual(len(self.needs_you_doc["cases"]), 18)
        self.assertEqual(known_difference_violations(self.needs_you_doc), [])

    def test_attention_cases_lock_summary_rules(self):
        badge = self.attention_by_name["badge_rules"]["expected"]
        self.assertTrue(badge["items"])
        self.assertEqual(badge["needs_you"], len(badge["items"]))
        self.assertEqual(badge["more"], 0)
        items = {item["session_id"]: item for item in badge["items"]}

        # Muted sessions remain counted in attention.
        self.assertTrue(items["s-muted"]["muted"])
        self.assertFalse(items["s-muted"]["notify"])
        self.assertTrue(items["s-space-muted"]["muted"])
        self.assertFalse(items["s-space-muted"]["notify"])
        self.assertFalse(items["s-allowed"]["muted"])
        self.assertTrue(items["s-allowed"]["notify"])

        # Quiet and assistant conversations stay excluded.
        self.assertNotIn("s-quiet", items)
        self.assertNotIn("s-assistant", items)

        # Delegating question counts with notify=false; mixed session uses handed card.
        self.assertEqual(items["s-looking"]["kind"], "question")
        self.assertFalse(items["s-looking"]["notify"])
        self.assertEqual(items["s-mixed"]["interaction_id"], "ix-mixed-plan")
        self.assertTrue(items["s-mixed"]["notify"])

        # Screen representations: elicitation notifies, terminal dialog before card does not.
        self.assertEqual(items["s-elicitation"]["kind"], "screen")
        self.assertNotIn("interaction_id", items["s-elicitation"])
        self.assertTrue(items["s-elicitation"]["notify"])
        self.assertEqual(items["s-dialog"]["kind"], "screen")
        self.assertNotIn("interaction_id", items["s-dialog"])
        self.assertFalse(items["s-dialog"]["notify"])

        # deciding_only: counted, notify=false.
        deciding_only = self.attention_by_name["deciding_only"]["expected"]
        self.assertEqual(deciding_only["needs_you"], 1)
        self.assertEqual(len(deciding_only["items"]), 1)
        self.assertEqual(deciding_only["items"][0]["session_id"], "s-looking")
        self.assertEqual(deciding_only["items"][0]["kind"], "question")
        self.assertEqual(deciding_only["items"][0]["interaction_id"], "ix-looking")
        self.assertFalse(deciding_only["items"][0]["notify"])

        # deciding_beside_elicitation: screen item with notify=true.
        both = self.attention_by_name["deciding_beside_elicitation"]["expected"]
        self.assertEqual(both["needs_you"], 1)
        self.assertEqual(len(both["items"]), 1)
        self.assertEqual(both["items"][0]["session_id"], "s-both")
        self.assertEqual(both["items"][0]["kind"], "screen")
        self.assertNotIn("interaction_id", both["items"][0])
        self.assertTrue(both["items"][0]["notify"])

        # card_read_after_a_working_row: card does not count while row says working.
        late_case = self.attention_by_name["card_read_after_a_working_row"]
        self.assertEqual(late_case["input"]["sessions"][0]["state"], "working")
        self.assertEqual(len(late_case["input"]["interactions"]), 1)
        self.assertEqual(late_case["expected"], {"needs_you": 0, "more": 0, "items": []})

        # nothing_needs_you: explicit zero and empty items list.
        empty = self.attention_by_name["nothing_needs_you"]["expected"]
        self.assertEqual(empty, {"needs_you": 0, "more": 0, "items": []})

    def test_needs_you_cases_lock_divergences_from_attention(self):
        # Muted and quiet agents stay listed as rows but leave badge_rows, badge, and header.
        mq = self.needs_you_by_name["muted_and_quiet_agents_are_rows_but_not_on_the_badge"]["expected"]
        row_ids = [row["id"] for row in mq["rows"]]
        badge_ids = [row["id"] for row in mq["badge_rows"]]
        self.assertEqual(
            row_ids,
            ["agent:studio/s1", "agent:studio/s2", "agent:studio/s3", "agent:macbook/s4", "agent:macbook/s5"],
        )
        self.assertEqual(badge_ids, ["agent:studio/s3", "agent:macbook/s5"])
        self.assertEqual(mq["badge"], 2)
        self.assertEqual(mq["header"], 2)
        for excluded in ("agent:studio/s1", "agent:studio/s2", "agent:macbook/s4"):
            self.assertIn(excluded, row_ids)
            self.assertNotIn(excluded, badge_ids)

        # Quiet task with a card stays a row but leaves badge_rows, badge, and header.
        qc = self.needs_you_by_name["a_quiet_tasks_card_is_a_row_but_not_on_the_badge"]["expected"]
        self.assertEqual([r["id"] for r in qc["rows"]], ["agent:macbook/q", "agent:macbook/p"])
        self.assertEqual([r["id"] for r in qc["badge_rows"]], ["agent:macbook/p"])
        self.assertEqual(qc["badge"], 1)
        self.assertEqual(qc["header"], 1)

        # Delegating question is listed but counts nowhere.
        held_case = self.needs_you_by_name["a_held_card_is_listed_but_counts_nowhere"]
        self.assertEqual(held_case["input"]["interactions"][0]["kind"], "question")
        self.assertTrue(held_case["input"]["interactions"][0]["delegating"])
        held_exp = held_case["expected"]
        self.assertEqual(held_exp["rows"], [{"id": "agent:studio/d", "cards": ["ix-delegating"]}])
        self.assertEqual(held_exp["badge_rows"], [])
        self.assertEqual(held_exp["badge"], 0)
        self.assertEqual(held_exp["header"], 0)

        # Routed terminal question (delegating screen) is supervisor-held: no row at all.
        routed_case = self.needs_you_by_name["a_routed_terminal_question_is_held"]
        self.assertEqual(routed_case["input"]["interactions"][0]["kind"], "screen")
        self.assertTrue(routed_case["input"]["interactions"][0]["delegating"])
        self.assertEqual(routed_case["expected"], {"rows": [], "badge_rows": [], "badge": 0, "header": 0})

        # Directory-hidden session and its card count nowhere.
        hidden_case = self.needs_you_by_name["a_directory_hidden_card_counts_nowhere"]
        hidden_session = next(s for s in hidden_case["input"]["sessions"] if s["session_id"] == "h")
        self.assertTrue(hidden_session["hidden_by_directory"])
        hidden_exp = hidden_case["expected"]
        self.assertEqual(hidden_exp["rows"], [{"id": "agent:studio/v", "cards": ["ix-visible"]}])
        self.assertEqual(hidden_exp["badge_rows"], [{"id": "agent:studio/v", "cards": ["ix-visible"]}])
        self.assertEqual(hidden_exp["badge"], 1)
        self.assertEqual(hidden_exp["header"], 1)

        # Cross-set divergence check: delegating question counts in attention but not in needs-you.
        att_deciding = self.attention_by_name["deciding_only"]["expected"]["needs_you"]
        self.assertNotEqual(att_deciding, held_exp["badge"])

    def test_surfaces_table_keeps_decisions_and_attention_test_refs(self):
        expected_decisions = {
            "web.agents_unscoped": {"D1", "D2", "D11"},
            "web.agents_scoped": {"D1", "D11"},
            "desktop.dock": {"D1", "D2", "D11"},
            "server.link": {"D3", "D1", "D11"},
        }
        for row_id, want in expected_decisions.items():
            row = self.surfaces_by_id[row_id]
            self.assertEqual(row["status"], "differs", row_id)
            self.assertEqual(set(row["decisions"]), want, row_id)

        web_tests = {
            (entry["file"], entry["symbol"]) for entry in self.surfaces_by_id["web.agents_unscoped"]["tests"]
        }
        self.assertIn(("web/src/lib/attention-fixture.test.ts", "stateCounts"), web_tests)

        link_tests = {(entry["file"], entry["symbol"]) for entry in self.surfaces_by_id["server.link"]["tests"]}
        self.assertIn(
            ("server/internal/assistant/fleet_attention_test.go", "TestLinkAttentionFollowsTheSharedFixtures"),
            link_tests,
        )

    def test_mapping_section_references_existing_paths_and_decisions(self):
        for token in (
            "spec/fixtures/attention/cases.json",
            "spec/fixtures/needs-you/cases.json",
            "D1",
            "D2",
            "D6",
            "D11",
            "hidden_by_directory",
            "delegating",
        ):
            self.assertIn(token, self.mapping_section)

        refs = referenced_repo_paths(self.mapping_section)
        self.assertGreaterEqual(len(refs), 8)
        self.assertEqual(missing_repo_paths(self.mapping_section), [])

    def test_check_fast_map_selects_this_guard(self):
        expected = "suite:scripts/test/test_attention_needs_you_mapping.py"
        for rel in (
            "spec/fixtures/attention/cases.json",
            "spec/fixtures/attention/README.md",
            "spec/fixtures/needs-you/cases.json",
            "spec/fixtures/counts/surfaces.json",
            "spec/fixtures/counts/README.md",
            "scripts/test/test_attention_needs_you_mapping.py",
        ):
            with self.subTest(path=rel):
                self.assertIn(expected, check_fast_map.checks(rel))
        self.assertNotIn(expected, check_fast_map.checks("docs/README.md"))

    def test_helpers_reject_planted_violations(self):
        planted_kd = {"cases": [{"name": "x", "known_differences": {"android": {"decision": "D1"}}}]}
        self.assertEqual(known_difference_violations(planted_kd), ["x: ['android']"])
        self.assertEqual(
            missing_repo_paths("See `spec/fixtures/attention/does_not_exist.json` and `native/missing.rs`."),
            ["native/missing.rs", "spec/fixtures/attention/does_not_exist.json"],
        )
        with self.assertRaises(AssertionError):
            extract_mapping_section("# Title\n\nNo mapping section here.\n")


if __name__ == "__main__":
    unittest.main()
