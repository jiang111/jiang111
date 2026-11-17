# vps-egress-monitor

监控一台 VPS 的出口流量：流向哪些站点、各多少字节、什么时候，并用带密码的网页查看。

## 组成

| 部分 | 运行身份 | 作用 |
|---|---|---|
| `rustnet.service` | root 启动后降权为 nobody | [RustNet](https://github.com/domcyrus/rustnet) 抓包，每条连接关闭时往 `/var/log/rustnet/conn-*.jsonl` 写一行（域名、字节数、时间） |
| `egress-ingest.service` | root | `egress.py ingest`，每分钟把日志增量写进 SQLite，并释放已入库日志占的磁盘 |
| `egress-web.service` | egress（非特权，数据库只读） | `egress.py serve`，网页和接口，默认端口 8686 |

路径：代码 `/opt/egress-monitor/`，数据库 `/var/lib/egress-monitor/egress.db`，配置 `/etc/egress-monitor/config.json`（端口、密码哈希、会话密钥）。

## 部署

VPS 上先装 RustNet（musl 静态包解压后把 `rustnet` 放进 `/usr/local/bin/`），然后在本机：

```bash
./deploy.sh root@主机
```

首次部署会生成访问密码并打印一次。之后改代码重新跑同一条命令即可，不会重启 RustNet。

## 日常操作

```bash
python3 /opt/egress-monitor/egress.py setpw && systemctl restart egress-web   # 换密码，旧登录全部失效
systemctl status rustnet egress-ingest egress-web
journalctl -u egress-web -n 50        # 登录失败会记一行来源 IP
python3 -m unittest discover -s tests  # 本机跑测试
```

## 统计口径

- 只统计出站连接。入站的判定：RustNet 标了 `incoming`；或者 TCP 连接没有方向且本机端口是监听端口（监控启动前就存在的代理客户端长连接）；或者没有方向且本机一个字节都没发（扫描器打到未监听端口的探测）。
- 站点取 TLS SNI / QUIC / HTTP Host 识别出的域名并归并到主域名；识别不出的按目的 IP 列出。
- DNS 解析请求单独归到「DNS 查询」，不算到被查询的域名头上。
- 时间是连接关闭的时刻，小时聚合按这个时刻归桶。

## 已知边界

- **字节数在连接关闭时才记录**：长连接要等断开才出现，且整条连接的流量都算在关闭的那个小时。
- **不要随手重启 `rustnet`**：它退出时不会补记未关闭的连接，重启那一刻还开着的连接流量全部丢失。日志也因此不做轮转，而是由入库进程用 `fallocate --punch-hole` 原地释放磁盘，所以 `ls` 看到的日志文件很大但 `du` 很小。
- **域名靠明文握手识别**：ECH、直连 IP、非 TLS/HTTP 协议只能落到 IP。
- **分不出代理用户**：只看得到本机进程（如 v2ray）发起的出站连接。
- **明文 HTTP**：密码和页面内容在链路上都是明文。要加密就在前面放一个带证书的反向代理。
- **保留期**：连接明细 7 天，小时聚合 1 年（`egress.py` 顶部的 `DETAIL_KEEP` / `HOURLY_KEEP`）。
- **规模**：单机 SQLite 加每分钟入库。日连接数到千万级（估计值，未实测）或需要多账号权限时，下一级方案是 ClickHouse + Grafana。
