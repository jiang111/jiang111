#!/usr/bin/env bash
# 部署 / 更新到 VPS：./deploy.sh root@主机
# 首次部署会生成访问密码并打印一次。不会重启 rustnet（重启会丢掉未关闭连接的字节数）。
set -euo pipefail
HOST=${1:?用法: ./deploy.sh root@主机}
cd "$(dirname "$0")"

ssh "$HOST" '
  set -e
  command -v rustnet >/dev/null || { echo "先安装 RustNet，见 README"; exit 1; }
  id -u egress >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin egress
  install -d -m 755 /opt/egress-monitor /var/log/rustnet
  # setgid 目录：root 写出的数据库和配置自动归 egress 组，网页进程只读
  install -d -m 2750 -o root -g egress /var/lib/egress-monitor /etc/egress-monitor
'
scp -q egress.py index.html app.js app.css "$HOST:/opt/egress-monitor/"
scp -q deploy/rustnet.service deploy/egress-ingest.service deploy/egress-web.service "$HOST:/etc/systemd/system/"
ssh "$HOST" '
  set -e
  systemctl daemon-reload
  [ -f /etc/egress-monitor/config.json ] || python3 /opt/egress-monitor/egress.py setpw
  systemctl enable --now rustnet egress-ingest egress-web
  systemctl restart egress-ingest egress-web
  sleep 2
  systemctl is-active rustnet egress-ingest egress-web
'
