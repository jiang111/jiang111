"""密码、会话、防爆破和 HTTP 接口的测试。HTTP 部分起真实服务走真实请求。"""
import http.client
import json
import os
import sys
import tempfile
import threading
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import egress  # noqa: E402
from test_ingest import HOUR, LISTEN, TS_EPOCH, ev  # noqa: E402

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


class PasswordTest(unittest.TestCase):
    def test_correct_password_verifies(self):
        self.assertTrue(egress.verify_password("s3cret", egress.hash_password("s3cret")))

    def test_wrong_password_is_rejected(self):
        self.assertFalse(egress.verify_password("s3cres", egress.hash_password("s3cret")))

    def test_hash_is_salted(self):
        self.assertNotEqual(egress.hash_password("s3cret"), egress.hash_password("s3cret"))

    def test_malformed_stored_hash_is_rejected(self):
        self.assertFalse(egress.verify_password("s3cret", "garbage"))


class TokenTest(unittest.TestCase):
    def test_token_is_valid_until_expiry(self):
        tok = egress.make_token(b"key", 1000)
        self.assertTrue(egress.check_token(b"key", tok, 999))
        self.assertFalse(egress.check_token(b"key", tok, 1000))

    def test_token_with_extended_expiry_is_rejected(self):
        tok = egress.make_token(b"key", 1000)
        forged = "9999" + tok[tok.index("."):]
        self.assertFalse(egress.check_token(b"key", forged, 999))

    def test_token_signed_with_other_key_is_rejected(self):
        self.assertFalse(egress.check_token(b"key", egress.make_token(b"other", 1000), 999))

    def test_garbage_token_is_rejected(self):
        for tok in ("", "abc", "1.2.3", "x.y", None):
            self.assertFalse(egress.check_token(b"key", tok, 0))


class LockoutTest(unittest.TestCase):
    def test_ip_is_blocked_after_five_failures(self):
        lock = egress.Lockout()
        for _ in range(4):
            lock.fail("1.1.1.1", 100)
        self.assertFalse(lock.blocked("1.1.1.1", 100))
        lock.fail("1.1.1.1", 100)
        self.assertTrue(lock.blocked("1.1.1.1", 101))

    def test_other_ips_are_not_affected(self):
        lock = egress.Lockout()
        for _ in range(5):
            lock.fail("1.1.1.1", 100)
        self.assertFalse(lock.blocked("2.2.2.2", 101))

    def test_block_expires_after_15_minutes(self):
        lock = egress.Lockout()
        for _ in range(5):
            lock.fail("1.1.1.1", 100)
        self.assertTrue(lock.blocked("1.1.1.1", 100 + 899))
        self.assertFalse(lock.blocked("1.1.1.1", 100 + 900))

    def test_success_clears_failures(self):
        lock = egress.Lockout()
        for _ in range(4):
            lock.fail("1.1.1.1", 100)
        lock.success("1.1.1.1")
        lock.fail("1.1.1.1", 100)
        self.assertFalse(lock.blocked("1.1.1.1", 101))

    def test_table_size_is_bounded(self):
        lock = egress.Lockout(max_entries=50)
        for i in range(500):
            lock.fail(f"10.0.{i // 256}.{i % 256}", 100)
        self.assertLessEqual(len(lock), 50)


class HttpTest(unittest.TestCase):
    PASSWORD = "correct horse"

    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.db_path = os.path.join(cls.tmp.name, "egress.db")
        db = egress.open_db(cls.db_path)
        with db:
            egress.store(db, [egress.classify(e, LISTEN) for e in (
                ev(dpi_domain="a.big.com", bytes_sent=10, bytes_received=5000),
                ev(dpi_domain="small.org", bytes_sent=1, bytes_received=1),
            )])
        db.close()
        cls.cfg = {"password_hash": egress.hash_password(cls.PASSWORD), "secret": "0" * 64}

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def setUp(self):
        # 每个用例一个新服务，防爆破计数互不影响
        self.srv = egress.make_server(self.cfg, self.db_path, ROOT, host="127.0.0.1", port=0)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.addCleanup(self.srv.server_close)
        self.addCleanup(self.srv.shutdown)
        self.range = f"from={HOUR}&to={HOUR + 3600}&tz=480"

    def req(self, method, path, body=None, cookie=None):
        conn = http.client.HTTPConnection("127.0.0.1", self.srv.server_address[1], timeout=5)
        headers = {}
        if cookie:
            headers["Cookie"] = cookie
        if body is not None:
            body = json.dumps(body)
            headers["Content-Type"] = "application/json"
        conn.request(method, path, body=body, headers=headers)
        resp = conn.getresponse()
        data = resp.read()
        conn.close()
        return resp, data

    def login(self, password=None):
        resp, _ = self.req("POST", "/api/login", {"password": password or self.PASSWORD})
        cookie = (resp.getheader("Set-Cookie") or "").split(";")[0]
        return resp, cookie

    def test_api_without_session_is_refused(self):
        for path in ("/api/overview?" + self.range, "/api/site?domain=big.com&" + self.range):
            resp, data = self.req("GET", path)
            self.assertEqual(resp.status, 401)
            self.assertNotIn(b"big.com", data)

    def test_wrong_password_is_refused_and_sets_no_cookie(self):
        resp, cookie = self.login("nope")
        self.assertEqual(resp.status, 401)
        self.assertEqual(cookie, "")

    def test_login_sets_httponly_strict_cookie(self):
        resp, _ = self.login()
        self.assertEqual(resp.status, 200)
        attrs = resp.getheader("Set-Cookie")
        self.assertIn("HttpOnly", attrs)
        self.assertIn("SameSite=Strict", attrs)

    def test_overview_returns_totals_trend_and_ranked_sites(self):
        _, cookie = self.login()
        resp, data = self.req("GET", "/api/overview?" + self.range, cookie=cookie)
        self.assertEqual(resp.status, 200)
        got = json.loads(data)
        self.assertEqual(got["totals"], {"up": 11, "down": 5001, "conns": 2, "domains": 2})
        self.assertEqual([s["domain"] for s in got["sites"]], ["big.com", "small.org"])
        self.assertEqual(got["bucket"], "hour")
        self.assertEqual(got["trend"], [{"t": HOUR, "up": 11, "down": 5001}])

    def test_overview_reports_time_of_latest_recorded_connection(self):
        _, cookie = self.login()
        _, data = self.req("GET", "/api/overview?" + self.range, cookie=cookie)
        self.assertEqual(json.loads(data)["latest"], TS_EPOCH)

    def test_overview_search_filters_sites(self):
        _, cookie = self.login()
        _, data = self.req("GET", "/api/overview?q=small&" + self.range, cookie=cookie)
        self.assertEqual([s["domain"] for s in json.loads(data)["sites"]], ["small.org"])

    def test_long_range_uses_day_buckets(self):
        _, cookie = self.login()
        _, data = self.req("GET", f"/api/overview?from={HOUR - 10 * 86400}&to={HOUR + 3600}&tz=480",
                           cookie=cookie)
        self.assertEqual(json.loads(data)["bucket"], "day")

    def test_site_returns_hosts_and_connections(self):
        _, cookie = self.login()
        resp, data = self.req("GET", "/api/site?domain=big.com&" + self.range, cookie=cookie)
        self.assertEqual(resp.status, 200)
        got = json.loads(data)
        self.assertEqual([h["host"] for h in got["hosts"]], ["a.big.com"])
        self.assertEqual(got["conns"][0]["down"], 5000)
        self.assertEqual(got["trend"], [{"t": HOUR, "up": 10, "down": 5000}])

    def test_tampered_cookie_is_refused(self):
        _, cookie = self.login()
        resp, _ = self.req("GET", "/api/overview?" + self.range, cookie=cookie[:-1] + "0x"[cookie[-1] == "0"])
        self.assertEqual(resp.status, 401)

    def test_bad_parameters_return_400(self):
        _, cookie = self.login()
        for qs in ("from=abc&to=1", "from=10&to=5", "", f"from=0&to={HOUR}&tz=99999"):
            resp, _ = self.req("GET", "/api/overview?" + qs, cookie=cookie)
            self.assertEqual(resp.status, 400, qs)

    def test_sixth_attempt_after_five_failures_is_locked_even_with_right_password(self):
        for _ in range(5):
            self.assertEqual(self.login("nope")[0].status, 401)
        self.assertEqual(self.login()[0].status, 429)

    def test_logout_clears_cookie(self):
        _, cookie = self.login()
        resp, _ = self.req("POST", "/api/logout", cookie=cookie)
        self.assertIn("Max-Age=0", resp.getheader("Set-Cookie"))

    def test_index_is_served_with_content_security_policy(self):
        resp, data = self.req("GET", "/")
        self.assertEqual(resp.status, 200)
        self.assertIn("text/html", resp.getheader("Content-Type"))
        self.assertIn("default-src 'self'", resp.getheader("Content-Security-Policy"))
        self.assertIn(b"<html", data)

    def test_only_whitelisted_static_files_are_served(self):
        for path in ("/egress.py", "/../egress.py", "/tests/test_web.py", "/nope"):
            self.assertEqual(self.req("GET", path)[0].status, 404, path)

    def test_oversized_login_body_is_refused(self):
        resp, _ = self.req("POST", "/api/login", {"password": "x" * 10000})
        self.assertEqual(resp.status, 400)


if __name__ == "__main__":
    unittest.main()
