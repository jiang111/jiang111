#!/usr/bin/env python3
"""VPS 出口流量监控：把 RustNet 的连接日志入库聚合，并提供带密码的网页查看。

子命令：
  ingest   循环把 /var/log/rustnet/conn-*.jsonl 增量入库（需要 root：日志属主是 nobody 0600）
  serve    启动网页服务（以非特权用户运行，只读数据库）
  setpw    生成随机密码并写入配置，密码只打印这一次
"""
import argparse
import glob
import hashlib
import hmac
import ipaddress
import json
import os
import re
import secrets
import sqlite3
import subprocess
import sys
import threading
import time
from datetime import datetime
from http.cookies import CookieError, SimpleCookie
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, quote, urlsplit

DNS_BUCKET = "DNS 查询"
DETAIL_KEEP = 7 * 86400
HOURLY_KEEP = 365 * 86400
CHUNK = 32 * 1024 * 1024

# 常见的两级公共后缀；不在表里的按「最后两段」取主域名
_TWO_LEVEL = frozenset("""
co.uk org.uk ac.uk gov.uk me.uk com.cn net.cn org.cn gov.cn edu.cn com.hk com.tw com.mo
co.jp ne.jp or.jp ac.jp go.jp co.kr or.kr com.au net.au org.au edu.au co.nz com.sg com.my
co.in co.id co.th com.vn com.ph com.br com.mx com.ar com.co com.tr co.za com.ua com.ru
co.il com.sa com.eg com.pk com.bd com.ng
""".split())
_HOST_RE = re.compile(
    r"^(?=.{1,253}$)[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)*$")
_APP_RE = re.compile(r"^[A-Za-z0-9 ._/+-]{1,32}$")
_PROC_RE = re.compile(r"^[\w .:@/+-]{1,64}$")

SCHEMA = """
CREATE TABLE IF NOT EXISTS conn (
  ts INTEGER NOT NULL,      -- 连接关闭时刻，epoch 秒
  dur INTEGER NOT NULL,
  host TEXT NOT NULL,       -- 完整域名，认不出时是 IP
  domain TEXT NOT NULL,     -- 主域名
  ip TEXT NOT NULL,
  port INTEGER NOT NULL,
  proto TEXT NOT NULL,
  app TEXT,
  up INTEGER NOT NULL,
  down INTEGER NOT NULL,
  proc TEXT
);
CREATE INDEX IF NOT EXISTS conn_domain_ts ON conn(domain, ts);
CREATE INDEX IF NOT EXISTS conn_ts ON conn(ts);
CREATE TABLE IF NOT EXISTS hourly (
  hour INTEGER NOT NULL,    -- 整点，epoch 秒
  domain TEXT NOT NULL,
  up INTEGER NOT NULL,
  down INTEGER NOT NULL,
  conns INTEGER NOT NULL,
  PRIMARY KEY (hour, domain)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY, inode INTEGER NOT NULL, offset INTEGER NOT NULL);
"""


# ---------- 分类 ----------

def _is_ip(s):
    try:
        ipaddress.ip_address(s)
        return True
    except ValueError:
        return False


def base_domain(host):
    """完整域名 → 主域名；IP 原样返回。"""
    if _is_ip(host):
        return host
    labels = host.split(".")
    if len(labels) <= 2:
        return host
    keep = 3 if ".".join(labels[-2:]) in _TWO_LEVEL else 2
    return ".".join(labels[-keep:])


def _clean_host(name):
    """域名来自 SNI / Host 头，是对端可控的不可信输入，不合法就丢弃。"""
    if not isinstance(name, str):
        return None
    name = name.strip().rstrip(".").lower()
    return name if _HOST_RE.match(name) else None


def _nonneg(v):
    return max(int(v or 0), 0)


def classify(ev, listen_ports):
    """一条 RustNet 事件 → 待入库的出站连接行；不是出站流量时返回 None。

    RustNet 里 source_* 恒为本机一侧。direction 只有抓到 TCP 握手时才有，
    所以监控启动前就存在的入站长连接要靠「本地端口是监听端口」来识别。
    UDP 不套用这条：v2ray 转发 UDP 时本地端口是随机的，可能与监听端口同号。
    """
    try:
        if ev.get("event") != "connection_closed":
            return None
        proto = ev.get("protocol")
        if proto not in ("TCP", "UDP"):
            return None
        direction = ev.get("direction")
        if direction == "incoming":
            return None
        if proto == "TCP" and direction is None and ev.get("source_port") in listen_ports:
            return None
        ip = str(ipaddress.ip_address(ev["destination_ip"]))
        port = int(ev["destination_port"])
        ts = int(datetime.fromisoformat(ev["timestamp"]).timestamp())
        up, down, dur = _nonneg(ev.get("bytes_sent")), _nonneg(ev.get("bytes_received")), \
            _nonneg(ev.get("duration_secs"))
    except (KeyError, TypeError, ValueError):
        return None
    if direction is None and up == 0:
        return None  # 本机一个字节都没发：是打到未监听端口的扫描探测，不是出站

    app =str(ev.get("dpi_protocol") or "").split(" (")[0].strip()
    app = app if _APP_RE.match(app) else None
    if app == "DNS" or port == 53:
        host = domain = DNS_BUCKET  # 解析请求不算流向被查询的站点，否则和真正的连接重复计数
    else:
        host = _clean_host(ev.get("dpi_domain")) or _clean_host(ev.get("destination_hostname")) or ip
        domain = base_domain(host)
    proc = ev.get("process_name")
    proc = proc if isinstance(proc, str) and _PROC_RE.match(proc) else None
    return {"ts": ts, "dur": dur, "host": host, "domain": domain, "ip": ip, "port": port,
            "proto": proto, "app": app, "up": up, "down": down, "proc": proc}


# ---------- 入库 ----------

def open_db(path):
    # 用默认的回滚日志模式：WAL 要求读者能写 -shm 文件，只读的网页进程打不开
    db = sqlite3.connect(path, timeout=30)
    db.executescript(SCHEMA)
    return db


def store(db, rows):
    """写入明细并累加小时聚合；不提交，由调用方决定事务边界。"""
    db.executemany(
        "INSERT INTO conn(ts,dur,host,domain,ip,port,proto,app,up,down,proc) "
        "VALUES(:ts,:dur,:host,:domain,:ip,:port,:proto,:app,:up,:down,:proc)", rows)
    agg = {}
    for r in rows:
        a = agg.setdefault((r["ts"] - r["ts"] % 3600, r["domain"]), [0, 0, 0])
        a[0] += r["up"]
        a[1] += r["down"]
        a[2] += 1
    db.executemany(
        "INSERT INTO hourly(hour,domain,up,down,conns) VALUES(?,?,?,?,?) "
        "ON CONFLICT(hour,domain) DO UPDATE SET "
        "up=up+excluded.up, down=down+excluded.down, conns=conns+excluded.conns",
        [(h, d, a[0], a[1], a[2]) for (h, d), a in agg.items()])


def punch_hole(path, length):
    """释放已入库前缀占用的磁盘块，文件大小和 RustNet 的写入位置都不变。

    RustNet 退出时不会补记未关闭连接的字节，所以不能靠重启它来轮转日志。
    """
    try:
        subprocess.run(["fallocate", "--punch-hole", "--offset", "0", "--length", str(length), path],
                       check=False, capture_output=True)
    except FileNotFoundError:
        pass


def _ingest_file(db, path, listen_ports, punch):
    """从上次的偏移读到最后一个换行。返回 (入库行数, 是否已读到文件末尾)。"""
    st = os.stat(path)
    saved = db.execute("SELECT inode, offset FROM files WHERE path=?", (path,)).fetchone()
    offset = saved[1] if saved and saved[0] == st.st_ino and saved[1] <= st.st_size else 0
    stored = 0
    with open(path, "rb") as f:
        while True:
            f.seek(offset)
            data = f.read(CHUNK)
            end = data.rfind(b"\n")
            if end < 0:
                return stored, not data
            rows = []
            for line in data[:end + 1].split(b"\n"):
                try:
                    ev = json.loads(line) if line else None
                except ValueError:
                    continue
                row = classify(ev, listen_ports) if isinstance(ev, dict) else None
                if row:
                    rows.append(row)
            offset += end + 1
            with db:  # 数据和偏移同一个事务，崩溃后既不丢也不重复
                store(db, rows)
                db.execute("INSERT OR REPLACE INTO files(path,inode,offset) VALUES(?,?,?)",
                           (path, st.st_ino, offset))
            punch(path, offset)
            stored += len(rows)


def ingest_dir(db, log_dir, listen_ports, punch=punch_hole):
    """增量入库目录下所有连接日志；已读完的旧文件（RustNet 重启后留下的）直接删除。"""
    paths = sorted(glob.glob(os.path.join(log_dir, "conn-*.jsonl")))
    total = 0
    for path in paths:
        stored, at_end = _ingest_file(db, path, listen_ports, punch)
        total += stored
        if at_end and path != paths[-1]:
            os.remove(path)
            with db:
                db.execute("DELETE FROM files WHERE path=?", (path,))
    return total


def prune(db, now):
    with db:
        db.execute("DELETE FROM conn WHERE ts < ?", (now - DETAIL_KEEP,))
        db.execute("DELETE FROM hourly WHERE hour < ?", (now - HOURLY_KEEP,))


# ---------- 查询 ----------

def _hour_floor(t):
    return t - t % 3600


def query_totals(db, t0, t1):
    up, down, conns, domains = db.execute(
        "SELECT coalesce(sum(up),0), coalesce(sum(down),0), coalesce(sum(conns),0), count(DISTINCT domain) "
        "FROM hourly WHERE hour >= ? AND hour < ?", (_hour_floor(t0), t1)).fetchone()
    return {"up": up, "down": down, "conns": conns, "domains": domains}


def query_sites(db, t0, t1, q="", limit=200):
    sql = "SELECT domain, sum(up), sum(down), sum(conns) FROM hourly WHERE hour >= ? AND hour < ?"
    args = [_hour_floor(t0), t1]
    if q:
        sql += " AND domain LIKE ? ESCAPE '\\'"
        args.append("%" + re.sub(r"([\\%_])", r"\\\1", q.lower()) + "%")
    sql += " GROUP BY domain ORDER BY sum(up)+sum(down) DESC, domain LIMIT ?"
    return [{"domain": d, "up": u, "down": dn, "conns": c}
            for d, u, dn, c in db.execute(sql, args + [limit])]


def query_trend(db, t0, t1, bucket, tz_min, domain=None):
    """bucket='hour' 或 'day'；按天时用查看者的时区（tz_min 为 UTC 以东的分钟数）切分。"""
    off = tz_min * 60
    expr = "((hour + :off) / 86400) * 86400 - :off" if bucket == "day" else "hour"
    sql = f"SELECT {expr} AS t, sum(up), sum(down) FROM hourly WHERE hour >= :t0 AND hour < :t1"
    if domain is not None:
        sql += " AND domain = :domain"
    sql += " GROUP BY t ORDER BY t"
    args = {"off": off, "t0": _hour_floor(t0), "t1": t1, "domain": domain}
    return [{"t": t, "up": u, "down": d} for t, u, d in db.execute(sql, args)]


def query_site(db, domain, t0, t1, limit=200):
    """某个主域名的子域名分布和最近连接；只覆盖还留着明细的最近 7 天。"""
    args = (domain, _hour_floor(t0), t1)
    hosts = [{"host": h, "up": u, "down": d, "conns": c} for h, u, d, c in db.execute(
        "SELECT host, sum(up), sum(down), count(*) FROM conn WHERE domain=? AND ts>=? AND ts<? "
        "GROUP BY host ORDER BY sum(up)+sum(down) DESC, host LIMIT 100", args)]
    cols = ("ts", "dur", "host", "ip", "port", "proto", "app", "up", "down", "proc")
    conns = [dict(zip(cols, r)) for r in db.execute(
        f"SELECT {','.join(cols)} FROM conn WHERE domain=? AND ts>=? AND ts<? "
        "ORDER BY ts DESC LIMIT ?", args + (limit,))]
    return {"hosts": hosts, "conns": conns}


# ---------- 认证 ----------

def hash_password(password):
    salt = secrets.token_bytes(16)
    digest = hashlib.scrypt(password.encode(), salt=salt, n=2 ** 14, r=8, p=1)
    return f"scrypt${salt.hex()}${digest.hex()}"


def verify_password(password, stored):
    try:
        kind, salt, digest = stored.split("$")
        got = hashlib.scrypt(password.encode(), salt=bytes.fromhex(salt), n=2 ** 14, r=8, p=1)
        return kind == "scrypt" and hmac.compare_digest(got, bytes.fromhex(digest))
    except (ValueError, AttributeError):
        return False


def _sign(key, exp):
    return hmac.new(key, str(exp).encode(), "sha256").hexdigest()


def make_token(key, exp):
    """无状态会话：过期时间 + HMAC。key 里含密码哈希，改密码后旧会话全部失效。"""
    return f"{exp}.{_sign(key, exp)}"


def check_token(key, token, now):
    try:
        exp, sig = token.split(".")
        return hmac.compare_digest(sig.encode(), _sign(key, int(exp)).encode()) and int(exp) > now
    except (ValueError, AttributeError):
        return False


class Lockout:
    """按来源 IP 防爆破：连续失败 max_fails 次后锁 lock_secs 秒。

    按 IP 而不是全局计数，否则公网上的扫描器会把正主也锁在外面；条目数有上限防止被撑爆内存。
    """

    def __init__(self, max_fails=5, lock_secs=900, max_entries=10000):
        self.max_fails, self.lock_secs, self.max_entries = max_fails, lock_secs, max_entries
        self._fails = {}  # ip -> [失败次数, 最后一次失败时刻]
        self._mutex = threading.Lock()

    def __len__(self):
        return len(self._fails)

    def blocked(self, ip, now):
        with self._mutex:
            entry = self._fails.get(ip)
            if entry and now - entry[1] >= self.lock_secs:
                del self._fails[ip]
                return False
            return bool(entry) and entry[0] >= self.max_fails

    def fail(self, ip, now):
        with self._mutex:
            entry = self._fails.get(ip)
            if entry is None or now - entry[1] >= self.lock_secs:
                self._fails.pop(ip, None)
                if len(self._fails) >= self.max_entries:
                    del self._fails[next(iter(self._fails))]
                entry = self._fails[ip] = [0, now]
            entry[0] += 1
            entry[1] = now

    def success(self, ip):
        with self._mutex:
            self._fails.pop(ip, None)


# ---------- 网页服务 ----------

COOKIE = "egress_session"
SESSION_SECS = 30 * 86400
MAX_BODY = 4096
STATIC = {
    "/": ("index.html", "text/html; charset=utf-8"),
    "/app.js": ("app.js", "text/javascript; charset=utf-8"),
    "/app.css": ("app.css", "text/css; charset=utf-8"),
}


def _range_params(qs):
    t0, t1, tz = int(qs["from"][0]), int(qs["to"][0]), int(qs.get("tz", ["0"])[0])
    if not (0 <= t0 < t1 < 2 ** 40 and -840 <= tz <= 840):
        raise ValueError("范围不合法")
    return t0, t1, tz, "hour" if t1 - t0 <= 3 * 86400 else "day"


def make_server(cfg, db_path, static_dir, host="0.0.0.0", port=None):
    key = (cfg["secret"] + cfg["password_hash"]).encode()
    lockout = Lockout()

    class Handler(BaseHTTPRequestHandler):
        timeout = 15  # 慢连接不长期占着线程
        server_version, sys_version = "egress", ""

        def log_message(self, *args):
            pass

        def _send(self, status, body, ctype="application/json; charset=utf-8", headers=()):
            self.send_response(status)
            self.send_header("Content-Type", ctype)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.send_header("Referrer-Policy", "no-referrer")
            self.send_header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
            for name, value in headers:
                self.send_header(name, value)
            self.end_headers()
            self.wfile.write(body)

        def _json(self, status, obj, headers=()):
            self._send(status, json.dumps(obj, ensure_ascii=False).encode(), headers=headers)

        def _authed(self):
            try:
                morsel = SimpleCookie(self.headers.get("Cookie", "")).get(COOKIE)
            except CookieError:
                return False
            return morsel is not None and check_token(key, morsel.value, time.time())

        def _body(self):
            try:
                length = int(self.headers.get("Content-Length", ""))
            except ValueError:
                return None
            if not 0 < length <= MAX_BODY:
                self.rfile.read(min(max(length, 0), 65536))  # 读掉再回 400，免得对端收到 RST
                return None
            try:
                return json.loads(self.rfile.read(length))
            except ValueError:
                return None

        def do_GET(self):
            url = urlsplit(self.path)
            if url.path in STATIC:
                name, ctype = STATIC[url.path]
                with open(os.path.join(static_dir, name), "rb") as f:
                    return self._send(200, f.read(), ctype)
            if url.path not in ("/api/overview", "/api/site"):
                return self._json(404, {"error": "not found"})
            if not self._authed():
                return self._json(401, {"error": "未登录"})
            qs = parse_qs(url.query)
            try:
                t0, t1, tz, bucket = _range_params(qs)
                domain = qs["domain"][0][:253] if url.path == "/api/site" else None
            except (KeyError, ValueError):
                return self._json(400, {"error": "参数不合法"})
            try:
                db = sqlite3.connect(f"file:{quote(db_path)}?mode=ro", uri=True, timeout=5)
            except sqlite3.Error:
                return self._json(503, {"error": "数据库不可用"})
            try:
                if domain is None:
                    out = {"totals": query_totals(db, t0, t1),
                           "sites": query_sites(db, t0, t1, qs.get("q", [""])[0][:100]),
                           "latest": db.execute("SELECT max(ts) FROM conn").fetchone()[0]}
                else:
                    out = query_site(db, domain, t0, t1)
                    out["detail_since"] = int(time.time()) - DETAIL_KEEP
                out["bucket"] = bucket
                out["trend"] = query_trend(db, t0, t1, bucket, tz, domain)
            except sqlite3.Error:
                return self._json(503, {"error": "数据库不可用"})
            finally:
                db.close()
            self._json(200, out)

        def do_POST(self):
            path = urlsplit(self.path).path
            if path == "/api/logout":
                return self._json(200, {"ok": True}, [
                    ("Set-Cookie", f"{COOKIE}=; Path=/; Max-Age=0; HttpOnly; SameSite=Strict")])
            if path != "/api/login":
                return self._json(404, {"error": "not found"})
            ip, now = self.client_address[0], time.time()
            if lockout.blocked(ip, now):
                return self._json(429, {"error": "尝试次数过多，15 分钟后再试"})
            body = self._body()
            password = body.get("password") if isinstance(body, dict) else None
            if not isinstance(password, str):
                return self._json(400, {"error": "参数不合法"})
            if not verify_password(password, cfg["password_hash"]):
                lockout.fail(ip, now)
                print(f"登录失败 {ip}", file=sys.stderr, flush=True)
                return self._json(401, {"error": "密码错误"})
            lockout.success(ip)
            token = make_token(key, int(now) + SESSION_SECS)
            # 明文 HTTP 部署，所以没有 Secure 属性
            self._json(200, {"ok": True}, [("Set-Cookie",
                       f"{COOKIE}={token}; Path=/; Max-Age={SESSION_SECS}; HttpOnly; SameSite=Strict")])

    srv = ThreadingHTTPServer((host, cfg.get("port", 8686) if port is None else port), Handler)
    srv.daemon_threads = True
    return srv


# ---------- 命令行 ----------

def listening_tcp_ports():
    """对外监听的 TCP 端口；只绑在回环地址上的不算。"""
    out = subprocess.run(["ss", "-Hltn"], capture_output=True, text=True, check=True).stdout
    ports = set()
    for line in out.splitlines():
        cols = line.split()
        if len(cols) < 4:
            continue
        addr, _, port = cols[3].rpartition(":")
        if port.isdigit() and not addr.startswith(("127.", "[::1]")):
            ports.add(int(port))
    return ports


def cmd_ingest(args):
    os.umask(0o027)  # 数据库对网页进程所在的组只读
    db = open_db(args.db)
    last_prune = 0
    while True:
        try:
            ingest_dir(db, args.logs, listening_tcp_ports())
            if time.time() - last_prune >= 3600:
                prune(db, int(time.time()))
                last_prune = time.time()
        except Exception as e:  # 单次失败不退出，下一轮从已提交的偏移继续
            print(f"入库失败: {e!r}", file=sys.stderr, flush=True)
        if args.once:
            return
        time.sleep(args.interval)


def cmd_serve(args):
    with open(args.config) as f:
        cfg = json.load(f)
    make_server(cfg, args.db, os.path.dirname(os.path.abspath(__file__))).serve_forever()


def cmd_setpw(args):
    cfg = {}
    if os.path.exists(args.config):
        with open(args.config) as f:
            cfg = json.load(f)
    alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
    password = "".join(secrets.choice(alphabet) for _ in range(20))
    cfg["password_hash"] = hash_password(password)
    cfg.setdefault("secret", secrets.token_hex(32))
    cfg.setdefault("port", 8686)
    # 原地写入，保留部署时设好的属组
    with os.fdopen(os.open(args.config, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o640), "w") as f:
        json.dump(cfg, f, indent=2)
    print(f"新密码（只显示这一次）: {password}")
    print("重启网页服务后生效: systemctl restart egress-web")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--db", default="/var/lib/egress-monitor/egress.db")
    ap.add_argument("--config", default="/etc/egress-monitor/config.json")
    sub = ap.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("ingest")
    p.add_argument("--logs", default="/var/log/rustnet")
    p.add_argument("--interval", type=int, default=60)
    p.add_argument("--once", action="store_true")
    p.set_defaults(fn=cmd_ingest)
    sub.add_parser("serve").set_defaults(fn=cmd_serve)
    sub.add_parser("setpw").set_defaults(fn=cmd_setpw)
    args = ap.parse_args()
    args.fn(args)


if __name__ == "__main__":
    main()
