"""Protected family owners use the same version and name rules at publication and install."""
import unittest

import hub_tools


class ProtectedOwnerTests(unittest.TestCase):
    def check(self, *names, owner="note-pad", engines=">=202612310000"):
        manifest = {"id": owner, "engines": {"persona": engines},
                    "contributes": {"mcp_tools": [{"id": name} for name in names]}}
        return hub_tools.check_manifest(owner, manifest, ["notepad_builtin"],
                                        {"note-pad": ["notepad_host"]})

    def test_new_names_require_the_exact_owner_and_a_free_name(self):
        self.assertEqual(self.check("notepad_find", "notepad_save"), [])
        for name in ("notepad_", "other_find", "notepad_builtin", "notepad_host"):
            with self.subTest(name=name):
                self.assertTrue(self.check(name))
        self.assertTrue(self.check("notepad_find", owner="notepad"))
        self.assertTrue(self.check("notepad_find", "notepad_host", engines=""))

    def test_effective_engine_floor(self):
        for value in ("", ">=202612302359", "<202612310001", ">=202612310000 <202612310000", "bad"):
            with self.subTest(value=value):
                self.assertIn("engines.persona", " ".join(self.check("notepad_find", engines=value)))
        self.assertEqual(self.check("notepad_find", engines=">=1 <202701010000 >=202612310001"), [])
        self.assertEqual(self.check(engines=""), [])
