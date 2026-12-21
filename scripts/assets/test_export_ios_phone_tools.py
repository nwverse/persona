"""Unit tests for scripts/assets/export_ios_phone_tools.py."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import export_ios_phone_tools as exporter  # noqa: E402


class MatchingTests(unittest.TestCase):
    def test_matching_skips_line_and_nested_block_comments_with_brackets_and_quotes(self):
        schema_call = (
            'Schema.object([\n'
            '    // range [0, 100) and "unmatched quote\n'
            '    "count": Schema.integer("Count of items"),\n'
            '    /* outer /* nested ) [ " */ still in comment ) */\n'
            '    "label": Schema.string("Display label")\n'
            '], required: ["count"])'
        )
        end = exporter.matching(schema_call, schema_call.index("("))
        self.assertEqual(end, len(schema_call))
        props, required = exporter.schema_object(schema_call)
        self.assertEqual(sorted(props), ["count", "label"])
        self.assertEqual(required, ["count"])

    def test_matching_raises_value_error_on_unterminated_strings_and_comments(self):
        for broken in (
            '("unterminated',
            '("trailing escape\\',
            '("""unterminated',
            '(/* unclosed block comment)',
        ):
            with self.subTest(broken=broken):
                with self.assertRaises(ValueError):
                    exporter.matching(broken, 0)

    def test_matching_handles_escaped_triple_quotes_in_multiline_strings(self):
        src = '("""prefix \\""" ) suffix""", "ok")'
        self.assertEqual(exporter.matching(src, 0), len(src))


if __name__ == "__main__":
    unittest.main()
