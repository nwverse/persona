"""A hub that reads a reference price list (docs/integrations/launchers.md "Reference prices").

MOCK_MODEL_PRICES=1: Claude Code's gateway model qwen-4-coder, which the built-in catalog does not list, carries a
made-up reference price marked `source: "openrouter"` in its launcher's model list (GET …/launchers/{name}/models), as a
hub with manager.json's model_prices.url does; the models the mock prices from the catalog keep that price, unmarked.
Unset: nothing changes.
"""
import os

HELP = "MOCK_MODEL_PRICES=1  Claude Code's gateway model qwen-4-coder priced from a reference price list (source openrouter)"
PRICES = {
    "gateway/qwen-4-coder": {"input": 0.4, "output": 1.6, "cache_read": 0.08, "source": "openrouter"},
}


def register(d):
    d.help(HELP)
    if os.environ.get("MOCK_MODEL_PRICES") != "1":
        return
    for m in d.hub.LAUNCHER_MODELS["claude"]["models"]:
        if m["id"] in PRICES:
            m["price"] = dict(PRICES[m["id"]])
