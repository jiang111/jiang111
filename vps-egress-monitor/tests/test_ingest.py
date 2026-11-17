"""分类、入库、聚合、清理的测试。事件形状取自 RustNet 1.7.0 的真实日志。"""
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import egress  # noqa: E402

LISTEN = {22, 10000, 42229}
TS = "2026-11-17T06:47:29.083772087+00:00"
TS_EPOCH = 1794898049  # 2026-11-17 06:47:29 UTC
HOUR = 1794895200  # 2026-11-17 06:00:00 UTC


def ev(**kw):
    base = {
        "event": "connection_closed", "protocol": "TCP",
        "source_ip": "192.0.2.10", "source_port": 51000,
        "destination_ip": "198.51.100.7", "destination_port": 443,
        "direction": "outgoing", "dpi_domain": "www.example.com",
        "dpi_protocol": "HTTPS (www.example.com)",
        "bytes_sent": 100, "bytes_received": 900, "duration_secs": 9,
        "process_name": "v2ray", "timestamp": TS,
    }
    base.update(kw)
    return {k: v for k, v in base.items() if v is not None}


class BaseDomainTest(unittest.TestCase):
    def test_subdomain_collapses_to_registrable_domain(self):
        self.assertEqual(egress.base_domain("rr1---sn-abc.googlevideo.com"), "googlevideo.com")

    def test_two_level_public_suffix_keeps_three_labels(self):
        self.assertEqual(egress.base_domain("www.bbc.co.uk"), "bbc.co.uk")
        self.assertEqual(egress.base_domain("a.b.com.cn"), "b.com.cn")

    def test_bare_domain_unchanged(self):
        self.assertEqual(egress.base_domain("example.com"), "example.com")

    def test_ip_address_unchanged(self):
        self.assertEqual(egress.base_domain("198.51.100.7"), "198.51.100.7")
        self.assertEqual(egress.base_domain("2001:db8::1"), "2001:db8::1")


class ClassifyTest(unittest.TestCase):
    def test_outgoing_https_is_attributed_to_sni(self):
        row = egress.classify(ev(dpi_domain="WWW.Example.COM."), LISTEN)
        self.assertEqual(row["host"], "www.example.com")
        self.assertEqual(row["domain"], "example.com")
        self.assertEqual((row["up"], row["down"], row["dur"]), (100, 900, 9))
        self.assertEqual(row["ts"], TS_EPOCH)
        self.assertEqual((row["ip"], row["port"], row["proto"], row["app"], row["proc"]),
                         ("198.51.100.7", 443, "TCP", "HTTPS", "v2ray"))

    def test_new_connection_event_is_ignored(self):
        self.assertIsNone(egress.classify(ev(event="new_connection"), LISTEN))

    def test_arp_is_ignored(self):
        self.assertIsNone(egress.classify(
            ev(protocol="ARP", direction=None, dpi_domain=None, dpi_protocol=None), LISTEN))

    def test_incoming_direction_is_ignored(self):
        self.assertIsNone(egress.classify(ev(direction="incoming"), LISTEN))

    def test_tcp_without_direction_on_listening_port_is_inbound(self):
        # v2ray 客户端侧的长连接：没有 direction，本地端口是监听端口
        self.assertIsNone(egress.classify(
            ev(direction=None, source_port=10000, dpi_domain=None, dpi_protocol=None,
               destination_ip="10.100.131.204", destination_port=48284), LISTEN))

    def test_tcp_without_direction_on_ephemeral_port_counts_as_egress(self):
        row = egress.classify(ev(direction=None), LISTEN)
        self.assertEqual(row["host"], "www.example.com")

    def test_udp_is_not_filtered_by_tcp_listening_ports(self):
        # v2ray 转发 UDP 用的本地端口可能与 TCP 监听端口同号，不能当入站丢掉
        row = egress.classify(
            ev(protocol="UDP", direction=None, source_port=10000,
               dpi_domain="video.example.com", dpi_protocol="QUIC (video.example.com)"), LISTEN)
        self.assertEqual(row["host"], "video.example.com")

    def test_unsolicited_packets_we_never_answered_are_inbound(self):
        # 公网扫描器打到未监听端口的 UDP 探测：没有方向，本机一个字节都没发
        self.assertIsNone(egress.classify(
            ev(protocol="UDP", direction=None, source_port=20721, dpi_domain=None, dpi_protocol=None,
               bytes_sent=0, bytes_received=98), LISTEN))

    def test_outgoing_connection_with_nothing_sent_is_still_egress(self):
        row = egress.classify(ev(direction="outgoing", bytes_sent=0, bytes_received=0), LISTEN)
        self.assertEqual(row["host"], "www.example.com")

    def test_dns_query_goes_to_dns_bucket_not_the_queried_name(self):
        row = egress.classify(
            ev(protocol="UDP", direction=None, destination_ip="8.8.8.8", destination_port=53,
               dpi_domain="example.com", dpi_protocol="DNS (example.com)"), LISTEN)
        self.assertEqual(row["host"], egress.DNS_BUCKET)
        self.assertEqual(row["domain"], egress.DNS_BUCKET)

    def test_missing_domain_falls_back_to_ip(self):
        row = egress.classify(ev(dpi_domain=None, dpi_protocol="HTTPS"), LISTEN)
        self.assertEqual(row["host"], "198.51.100.7")
        self.assertEqual(row["domain"], "198.51.100.7")

    def test_malformed_domain_falls_back_to_ip(self):
        row = egress.classify(ev(dpi_domain="<script>alert(1)</script>"), LISTEN)
        self.assertEqual(row["host"], "198.51.100.7")

    def test_event_with_invalid_ip_is_ignored(self):
        self.assertIsNone(egress.classify(ev(destination_ip="not-an-ip"), LISTEN))

    def test_non_tcp_udp_protocol_is_ignored(self):
        self.assertIsNone(egress.classify(ev(protocol="ICMP"), LISTEN))


class IngestTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.logs = os.path.join(self.tmp.name, "logs")
        os.mkdir(self.logs)
        self.db = egress.open_db(os.path.join(self.tmp.name, "egress.db"))
        self.addCleanup(self.db.close)
        self.punched = []

    def write(self, name, events, newline=True, mode="a"):
        path = os.path.join(self.logs, name)
        with open(path, mode) as f:
            for i, e in enumerate(events):
                last = i == len(events) - 1
                f.write(json.dumps(e) + ("\n" if newline or not last else ""))
        return path

    def run_ingest(self):
        return egress.ingest_dir(self.db, self.logs, LISTEN,
                                 punch=lambda p, n: self.punched.append((os.path.basename(p), n)))

    def hourly(self):
        return self.db.execute(
            "SELECT hour, domain, up, down, conns FROM hourly ORDER BY hour, domain").fetchall()

    def test_closed_events_are_stored_and_aggregated_by_hour_and_domain(self):
        self.write("conn-1.jsonl", [
            ev(), ev(dpi_domain="cdn.example.com", bytes_sent=1, bytes_received=2),
            ev(direction="incoming"),
            ev(dpi_domain="other.org", timestamp="2026-11-17T07:10:00+00:00"),
        ])
        self.assertEqual(self.run_ingest(), 3)
        self.assertEqual(self.hourly(), [
            (HOUR, "example.com", 101, 902, 2),
            (HOUR + 3600, "other.org", 100, 900, 1),
        ])
        hosts = [r[0] for r in self.db.execute("SELECT host FROM conn ORDER BY host")]
        self.assertEqual(hosts, ["cdn.example.com", "other.org", "www.example.com"])

    def test_second_run_only_reads_appended_lines(self):
        self.write("conn-1.jsonl", [ev()])
        self.run_ingest()
        self.write("conn-1.jsonl", [ev(bytes_sent=5, bytes_received=5)])
        self.assertEqual(self.run_ingest(), 1)
        self.assertEqual(self.hourly(), [(HOUR, "example.com", 105, 905, 2)])

    def test_partial_last_line_waits_until_completed(self):
        path = self.write("conn-1.jsonl", [ev()], newline=False)
        self.assertEqual(self.run_ingest(), 0)
        with open(path, "a") as f:
            f.write("\n")
        self.assertEqual(self.run_ingest(), 1)

    def test_garbage_line_is_skipped_without_blocking_later_lines(self):
        path = os.path.join(self.logs, "conn-1.jsonl")
        with open(path, "w") as f:
            f.write("not json\n" + json.dumps(ev()) + "\n")
        self.assertEqual(self.run_ingest(), 1)

    def test_ingested_prefix_is_punched(self):
        path = self.write("conn-1.jsonl", [ev()])
        self.run_ingest()
        self.assertEqual(self.punched, [("conn-1.jsonl", os.path.getsize(path))])

    def test_finished_older_file_is_deleted_and_newest_is_kept(self):
        old = self.write("conn-20261116-000000.jsonl", [ev()])
        new = self.write("conn-20261117-000000.jsonl", [ev()])
        self.assertEqual(self.run_ingest(), 2)
        self.assertFalse(os.path.exists(old))
        self.assertTrue(os.path.exists(new))

    def test_prune_drops_detail_after_7_days_and_hourly_after_1_year(self):
        now = TS_EPOCH + 8 * 86400
        self.write("conn-1.jsonl", [ev(), ev(timestamp="2025-11-01T00:00:00+00:00")])
        self.run_ingest()
        egress.prune(self.db, now)
        self.assertEqual(self.db.execute("SELECT count(*) FROM conn").fetchone()[0], 0)
        self.assertEqual([r[0] for r in self.hourly()], [HOUR])


class QueryTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.db = egress.open_db(os.path.join(self.tmp.name, "egress.db"))
        self.addCleanup(self.db.close)
        rows = [
            ev(dpi_domain="a.big.com", bytes_sent=10, bytes_received=5000),
            ev(dpi_domain="b.big.com", bytes_sent=10, bytes_received=1000),
            ev(dpi_domain="small.org", bytes_sent=1, bytes_received=1),
            ev(dpi_domain="a.big.com", bytes_sent=7, bytes_received=7,
               timestamp="2026-11-18T01:00:00+00:00"),
        ]
        egress.store(self.db, [egress.classify(r, LISTEN) for r in rows])
        self.t0, self.t1 = HOUR, HOUR + 3600

    def test_sites_are_ranked_by_total_bytes_within_range(self):
        got = egress.query_sites(self.db, self.t0, self.t1)
        self.assertEqual(got, [
            {"domain": "big.com", "up": 20, "down": 6000, "conns": 2},
            {"domain": "small.org", "up": 1, "down": 1, "conns": 1},
        ])

    def test_sites_search_matches_substring(self):
        got = egress.query_sites(self.db, self.t0, self.t1, q="mall")
        self.assertEqual([r["domain"] for r in got], ["small.org"])

    def test_search_treats_like_wildcards_literally(self):
        self.assertEqual(egress.query_sites(self.db, self.t0, self.t1, q="%"), [])

    def test_totals_cover_range(self):
        self.assertEqual(egress.query_totals(self.db, self.t0, self.t1),
                         {"up": 21, "down": 6001, "conns": 3, "domains": 2})

    def test_trend_by_hour(self):
        got = egress.query_trend(self.db, HOUR, HOUR + 86400, "hour", 0)
        self.assertEqual(got, [
            {"t": HOUR, "up": 21, "down": 6001},
            {"t": 1794963600, "up": 7, "down": 7},  # 2026-11-18 01:00 UTC
        ])

    def test_trend_by_day_uses_viewer_timezone(self):
        # UTC+8：11-17 06:00 UTC 与 11-18 01:00 UTC 分属本地 11-17 和 11-18
        got = egress.query_trend(self.db, HOUR, HOUR + 86400, "day", 480)
        self.assertEqual([r["t"] for r in got], [1794844800, 1794931200])  # 本地零点对应的 UTC 秒
        # UTC-8：同样两条分属本地 11-16 和 11-17
        got = egress.query_trend(self.db, HOUR, HOUR + 86400, "day", -480)
        self.assertEqual(got, [
            {"t": 1794816000, "up": 21, "down": 6001},
            {"t": 1794902400, "up": 7, "down": 7},
        ])

    def test_trend_can_be_limited_to_one_domain(self):
        got = egress.query_trend(self.db, HOUR, HOUR + 86400, "hour", 0, domain="small.org")
        self.assertEqual(got, [{"t": HOUR, "up": 1, "down": 1}])

    def test_site_detail_lists_hosts_and_recent_connections(self):
        got = egress.query_site(self.db, "big.com", self.t0, self.t1)
        self.assertEqual(got["hosts"], [
            {"host": "a.big.com", "up": 10, "down": 5000, "conns": 1},
            {"host": "b.big.com", "up": 10, "down": 1000, "conns": 1},
        ])
        self.assertEqual(len(got["conns"]), 2)
        self.assertEqual(got["conns"][0]["ip"], "198.51.100.7")


if __name__ == "__main__":
    unittest.main()
