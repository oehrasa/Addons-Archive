import sqlite3, tempfile, threading, unittest, urllib.error, urllib.request
from datetime import datetime, timedelta, timezone
from pathlib import Path

import archive, panel


class PanelTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.db = sqlite3.connect(self.root / "archive.db")
        self.db.executescript(archive.SCHEMA)

    def tearDown(self):
        self.db.close()
        self.tmp.cleanup()

    def test_no_run_yet(self):
        self.assertIn("No run yet", panel.render(self.root))

    def test_lists_only_missing_repos_escaped(self):
        self.db.execute("INSERT INTO repos(name,fails,reason) VALUES('a/<b>',3,'legal takedown')")
        self.db.execute("INSERT INTO repos(name,fails) VALUES('fine/repo',0)")
        self.db.commit()
        page = panel.render(self.root)
        self.assertIn("a/&lt;b&gt;", page)
        self.assertIn("legal takedown", page)
        self.assertNotIn("fine/repo", page)

    def test_shows_saved_run_and_git_failures(self):
        archive.save_run(self.db, ["x/broken"])
        page = panel.render(self.root)
        self.assertIn("x/broken", page)
        self.assertNotIn("overdue", page)

    def test_old_run_is_overdue(self):
        old = (datetime.now(timezone.utc) - timedelta(hours=40)).isoformat()
        self.db.execute("INSERT INTO last_run VALUES(?, '')", (old,))
        self.db.commit()
        self.assertIn("overdue", panel.render(self.root))

    def test_run_button_rejects_foreign_requests(self):
        started = []
        server = panel.make_server(self.root, 0, lambda: started.append(1))
        threading.Thread(target=server.serve_forever, daemon=True).start()
        url = f"http://127.0.0.1:{server.server_port}"

        def status(headers):
            try:
                req = urllib.request.Request(url + "/run", b"", headers)
                return urllib.request.urlopen(req).status
            except urllib.error.HTTPError as e:
                return e.code

        try:
            self.assertEqual(status({"Origin": "http://evil.example"}), 403)
            self.assertEqual(status({"Origin": url, "Host": "evil.example"}), 403)
            self.assertEqual(started, [])
            self.assertEqual(status({"Origin": url}), 200)  # after redirect to /
            self.assertEqual(started, [1])
        finally:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
