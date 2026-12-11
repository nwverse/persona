"""The mock hub's hooks for a composer that cannot send (#29052): a session that turns view-only and back, and a manager
that goes offline and comes back, each pushed as the hub pushes them."""
import socket
import unittest
from test_mock_hub_mesh import Mock


class ComposerStateMockTests(unittest.TestCase):
    def setUp(self):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        self.hub = Mock(port, MOCK_AGENTS="1")
        self.addCleanup(self.hub.stop)
        self.mid = "macbook"
        self.sid = "a1f3c2d4-0000-4000-8000-000000000001"

    def session(self):
        return next(s for s in self.hub.get("/api/v1/sessions")["sessions"]
                    if (s["machine_id"], s["session_id"]) == (self.mid, self.sid))

    def test_a_session_turns_view_only_and_back(self):
        before = self.session()
        changed = self.hub.get(f"/mock/session_send?mid={self.mid}&sid={self.sid}&send=0")["session"]
        self.assertFalse(changed["capabilities"]["send"])
        self.assertTrue(changed["capabilities"]["read"])
        self.assertGreater(changed["rev"], before["rev"])
        self.assertFalse(self.session()["capabilities"]["send"])
        back = self.hub.get(f"/mock/session_send?mid={self.mid}&sid={self.sid}&send=1")["session"]
        self.assertEqual(back.get("capabilities"), before.get("capabilities"), "the capabilities it had before")

    def test_a_manager_goes_offline_and_comes_back(self):
        roster = {m["id"]: m for m in self.hub.get("/api/v1/managers")["managers"]}
        self.assertTrue(roster["m-3fa21c"]["online"])
        self.assertFalse(self.hub.get("/mock/manager_online?id=m-3fa21c&online=0")["manager"]["online"])
        roster = {m["id"]: m for m in self.hub.get("/api/v1/managers")["managers"]}
        self.assertFalse(roster["m-3fa21c"]["online"])
        self.assertEqual(self.session()["state"], "unknown", "its computer's sessions, while their manager is offline")
        self.assertTrue(self.hub.get("/mock/manager_online?id=m-3fa21c&online=1")["manager"]["online"])
        self.assertNotEqual(self.session()["state"], "unknown")

    def test_bad_requests(self):
        for path in ("/mock/session_send?mid=macbook&sid=nope&send=0", "/mock/session_send?mid=macbook&sid=x",
                     "/mock/manager_online?id=nope&online=1", "/mock/manager_online?id=m-3fa21c&online=2"):
            with self.assertRaises(Exception, msg=path):
                self.hub.get(path)


if __name__ == "__main__":
    unittest.main()
