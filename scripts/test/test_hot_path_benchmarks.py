import importlib.util
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("hot_path_benchmarks.py")
SPEC = importlib.util.spec_from_file_location("hot_path_benchmarks", SCRIPT)
assert SPEC and SPEC.loader
hot = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(hot)


class HotPathSelectionTests(unittest.TestCase):
    def test_each_owning_package_selects_its_group(self):
        cases = {
            "server/internal/assistant/todo/projection/list.go": "todo",
            "server/internal/assistant/todolist/hotwindow.go": "todo",
            "server/internal/assistant/todo_lists.go": "todo",
            "server/internal/sessionlist/index.go": "catalog",
            "server/internal/hub/sessioncache/catalog.go": "catalog",
            "server/internal/assistant/traytell/traytell.go": "tray",
            "server/internal/assistant/tray/analysis.go": "tray",
            "server/internal/kb/disk_use.go": "kb",
            "server/internal/assistant/knowledge/kb_stats.go": "kb",
        }
        for path, group in cases.items():
            with self.subTest(path=path):
                self.assertEqual(hot.select_groups([path]), [group])

    def test_shared_count_recount_path_selects_todo_and_tray_in_stable_order(self):
        self.assertEqual(
            hot.select_groups(["server/internal/assistant/counts_view.go"]),
            ["todo", "tray"],
        )

    def test_unrelated_paths_select_nothing(self):
        paths = [
            "README.md",
            "server/internal/devices/devices.go",
            "server/internal/hub/routes.go",
            "web/src/lib/conversations.ts",
            "scripts/ci/server.sh",
        ]
        self.assertEqual(hot.select_groups(paths), [])
        self.assertEqual(hot.go_command([]), [])

    def test_command_is_bounded_to_selected_benchmark_owners(self):
        command = hot.go_command(["kb", "todo"], benchtime="1x")
        self.assertEqual(command[:2], ["go", "test"])
        self.assertIn("^TestHotPathScaleSmoke$", command)
        self.assertIn("^BenchmarkHotPathScale", command)
        self.assertIn("-benchmem", command)
        self.assertIn("-benchtime=1x", command)
        self.assertIn("./internal/kb", command)
        self.assertIn("./internal/assistant/todo/projection", command)
        self.assertIn("./internal/assistant/todolist", command)
        self.assertNotIn("./...", command)
        self.assertEqual(command[-2:], ["./internal/assistant/todo/projection", "./internal/assistant/todolist"])

    def test_unknown_group_is_rejected_by_argparse_choices(self):
        with self.assertRaises(SystemExit):
            hot.main(["plan", "--group", "not-a-group"])


if __name__ == "__main__":
    unittest.main()
