"""The fake hub's cloud computer (machine_cloud_mock.py): each scenario's states, without a server."""
import json
import os
import sys
import unittest

os.environ["MOCK_MACHINE_CLOUD"] = "1"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import machine_cloud_mock as mock  # noqa: E402


class Handler:
    def __init__(self, path, body=None):
        self.path, self.last_body, self.answer = path, json.dumps(body or {}).encode(), None

    def send_json(self, body, status=200):
        self.answer = (status, body)


class CloudMockTest(unittest.TestCase):
    def setUp(self):
        self.machines = [{"id": "nas", "online": False}]
        mock.install(self.machines)

    def ask(self, method, path, body=None):
        h = Handler(path, body)
        self.assertTrue(mock.route(h, method, self.machines, lambda: None))
        return h.answer

    def cloud(self):
        return self.ask("GET", "/api/v1/machines/nas/cloud")[1]

    def start(self):
        return self.ask("POST", "/api/v1/machines/nas/cloud/actions", {"action": "start", "confirm": True, "reconnect": True})

    def test_start_runs_through_to_online(self):
        self.ask("GET", "/mock/machine_cloud?scenario=ok&speed=0")
        self.assertEqual(self.cloud()["host"]["instance"]["state"], "stopped")
        self.assertEqual(self.start()[0], 202)
        self.assertEqual(self.cloud()["recovery"]["phase"], "done")
        self.assertTrue(self.machines[0]["online"])

    def test_no_capacity_refuses_once(self):
        self.ask("GET", "/mock/machine_cloud?scenario=no_capacity&speed=9")
        self.assertEqual((self.start()[0], self.start()[0]), (503, 202))

    def test_never_connects_and_unknown(self):
        self.ask("GET", "/mock/machine_cloud?scenario=never_connects&speed=0")
        self.start()
        got = self.cloud()
        self.assertEqual((got["host"]["instance"]["state"], got["recovery"]["phase"]), ("running", "failed"))
        self.assertFalse(self.machines[0]["online"])
        self.ask("GET", "/mock/machine_cloud?scenario=unknown")
        self.assertEqual(self.cloud()["host"]["instance"]["state"], "unknown")
        self.ask("GET", "/mock/machine_cloud?scenario=provider_off")
        self.assertEqual(self.cloud()["problem"]["code"], "provider_off")


if __name__ == "__main__":
    unittest.main()
