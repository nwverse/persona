"""A reply with a code block much taller than a screen (#25186; #25133 on the web): its title bar stays under the
chat's header while the block scrolls under it, and leaves with the block's bottom edge.

MOCK_CODE_BAR=1: an Agents chat on the MacBook ("Site config loader") whose answer has a short bash block, a Python
block of 140 lines, and words after it, so the long block can scroll past the header. Made-up content.
"""
import os

MODE = os.environ.get("MOCK_CODE_BAR", "")
HELP = ("MOCK_CODE_BAR=1  an Agents chat whose answer has a short bash block, a 140-line Python block and words after it "
        "(a long code block's title bar stays under the header, #25186)")

SESSION = "a1f3c2d4-0000-4000-8000-000000025186"
QUESTION = "Write the loader for the docs site's settings"
LAST = "Run it once to see that every option has its default."


def long_code():
    lines = ["import json", "from pathlib import Path", "", "", "class SiteConfig:",
             '    """Reads site.json and fills in defaults."""', ""]
    for i in range(1, 66):
        lines += [f"    def option_{i:02d}(self) -> str:",
                  f'        return self.values.get("option_{i}", "default {i}")']
    lines += ["", 'if __name__ == "__main__":', '    print(SiteConfig(Path("site.json")).option_01())']
    return "\n".join(lines)


REPLY = ("Install what it needs first:\n\n```bash\npip install -r requirements.txt\n```\n\n"
         "Then the loader itself, in `site_config.py`:\n\n```python\n" + long_code() + "\n```\n\n"
         "Each option falls back to its default when `site.json` leaves it out, so an old file keeps working.\n\n" + LAST)


def register(d):
    d.help(HELP)
    if MODE != "1":
        return
    hub = d.hub
    hub.ITEMS[SESSION] = [hub.it("user", "text", 6, text=QUESTION), hub.it("assistant", "text", 5, text=REPLY)]
    hub.SESSIONS.append(hub.sess("macbook", SESSION, "Site config loader", "/Users/me/code/docs-site", "done", "read",
                                 "docs-site", 18, "config", 2, 4, LAST))
