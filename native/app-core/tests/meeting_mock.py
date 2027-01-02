"""Offline adapter over the two mock fixture readers and the actual mock Markdown writer."""

import json
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "scripts" / "mock"))
from test_recording_minutes_debates_mock import MinutesDebatesFixtureTests, debates_mod  # noqa: E402
from test_recording_minutes_overview_mock import view  # noqa: E402


def main(directory: Path) -> None:
    MinutesDebatesFixtureTests.setUpClass()
    hub = MinutesDebatesFixtureTests.hub
    hub.MINUTES_ZONE = hub.zone_info("Asia/Shanghai")
    results = []
    for filename in ("documents.json", "malformed.json"):
        for doc in json.loads((directory / filename).read_text(encoding="utf-8")):
            card = view(doc.get("overview"))
            result = {"overview": card, "debates": debates_mod.clean_debates(doc.get("debates"), len(doc["decisions"]))}
            if filename == "documents.json":
                result["markdown"] = hub.minutes_markdown(
                    doc, {"started_at": doc["start"]}, doc["language"], doc.get("overview") if card else None
                )
            results.append(result)
    (directory / "mock.json").write_text(json.dumps(results, ensure_ascii=False), encoding="utf-8")


if __name__ == "__main__":
    main(Path(sys.argv[1]))
