# 站点申请审核 + 数据大屏 设计

参考 ProxyHub_Emby 的「节点申请审核」和「数据大屏」，按 emby-proxy 现有结构实现，不引入任何前端库和外部依赖。

已拍板（2026-11-04）：只读账号可提交申请、三态审核保留记录、通过后预填添加站点、新申请推通知、独立 `/dashboard` 页、
大屏新增国家分布 + 播放器排行（不做播放明细、不做省份）、只读账号可看大屏。

## 1. 站点申请审核

### 1.1 数据

`Config` 新增字段，和 `ViewerPasswords` 一样**只在主节点，不同步、不导出**：

```go
// 只读账号提交的站点申请（见 request.go）。只在本机，不同步、不导出
SiteRequests []*SiteRequest `json:"site_requests,omitempty"`

type SiteRequest struct {
    ID       string   `json:"id"`                 // randHex(4)
    Name     string   `json:"name"`
    Upstream string   `json:"upstream"`           // 主线路
    Backups  []string `json:"backups,omitempty"`  // 备用线路，最多 8 条
    Status   string   `json:"status"`             // pending | approved | rejected
    Reason   string   `json:"reason,omitempty"`   // 拒绝原因（可选）
    IP       string   `json:"ip"`                 // 提交者 IP
    UA       string   `json:"ua"`
    Created  int64    `json:"created"`
    Decided  int64    `json:"decided,omitempty"`
}
```

- 从节点 `apply()` 清空本机字段那一行追加 `SiteRequests = nil`。
- 已处理（approved / rejected）超过 90 天的记录在 `m.save()` 前清掉；pending 永不清。
- 上限 200 条 pending，超过拒绝提交（防刷）。

### 1.2 去重（提交时）

地址规范化：无协议补 `https://`，取 `host`（含端口）小写。

1. 对现有站点的 `Upstream` + `Backups` 逐条比 host：命中 → 返回 `{ok:false, exists:true, site:"站点名"}`，不入库。
   复用 `dupUpstream` 的比较逻辑（抽成 `sameHost(a, b string) bool`）。
2. 对 pending 申请：线路 host 集合有交集 → 用新内容覆盖旧申请（name / upstream / backups / ip / ua / created），返回 `{ok:true, replaced:true, name:"旧申请名"}`。
3. 否则新建，返回 `{ok:true}`。

### 1.3 接口（`request.go`）

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| `POST` | `/api/site-requests` | `authView` | 提交。body `{name, upstream, backups[]}`；名称 1–40 字，地址走 `validateSite` 同款 URL 校验。提交成功后 `m.notify("新站点申请：<名> <上游>")` |
| `GET` | `/api/site-requests` | `authView` | 全部记录，按 Created 倒序。viewer 返回时去掉 `ip` / `ua` |
| `PUT` | `/api/site-requests/{id}` | `auth` + `nodeReadOnly` | body `{action:"approve"}` 或 `{action:"reject", reason}`。approve 置 approved 并返回 `{ok, name, upstream, backups}`；reject 置 rejected 记 reason |
| `DELETE` | `/api/site-requests/{id}` | `auth` + `nodeReadOnly` | 删单条（清理用） |

`/api/state`（admin 和 viewerState 都）加 `pending_requests int`，前端顶栏红点用。

### 1.4 前端（`web/index.html`）

- 站点页工具栏加「申请站点」按钮（admin 和 viewer 都可见；viewer 当前只隐藏了添加站点等按钮）。弹窗：名称、主线路、备用线路（最后一格有值自动追加一格，最多 8）。提交后按返回显示三种提示：已提交等待审核 / 已替换旧申请「X」/ 已存在站点「X」。
- 站点 Tab 名字后带待审数字徽标（`pending_requests > 0` 时）。
- 新增「申请」子区块：admin 在站点页顶部折叠面板，viewer 在站点页同位置只读。列表项：名称、线路、状态 chip、时间、（admin 可见）IP / UA、拒绝原因。admin 行尾「通过」「拒绝」按钮，拒绝弹一个可选原因输入。
- 「通过」成功 → 直接打开现有「添加站点」弹窗，预填名称、上游、备用线路，toast「已从申请预填，请补端口 / 密钥后保存」。不自动建站点。

### 1.5 测试（`request_test.go`）

- 提交 → pending；重复线路命中现有站点 → exists；命中 pending → replaced 且只剩一条。
- approve / reject 状态与 reason；viewer 调 PUT 得 403；从节点调 PUT 得 409。
- viewer GET 看不到 ip / ua。
- 90 天清理只清已处理。
- 提交触发 notify（替换 `telegramAPI` 为测试服务器，沿用 notify_test 的做法）。

## 2. 每日统计新增维度

`DayStat` 加两个 map，和 `Hours` 一样在 `play()` 时计数（已过 30 分钟去重）：

```go
Countries map[string]int64 `json:"countries,omitempty"` // 国家代码 → 开播次数，"" 记为 "??"
Players   map[string]int64 `json:"players,omitempty"`   // 播放器名 → 开播次数
```

- `play(site, ip, item)` 签名改为 `play(site, ip, item, ua string)`，调用点 `proxy.go` 传 `r.Header.Get("User-Agent")`；国家由 `m.geoLookupStr(ip)` 得到。
- 播放器归一化 `playerName(ua string) string`（`daily.go`）：按子串匹配表映射到
  SenPlayer / Infuse / Forward / VidHub / Hills / Yamby / Fileball / Rex / 小幻影视 / 爆米花 / EplayerX / Emby Web / Emby iOS / Emby Android / Emby TV / Jellyfin，
  其余取 UA 第一个 token（去版本号，截 24 字），空 UA 记 `未知`。每张 map 最多 32 个 key，满了归入 `其他`。
- `mergedDaily` 合并：两张 map 逐 key 相加。`export(7)` 上报自动带上（结构体序列化）。旧 `daily.json` 读入后 map 为 nil，`acc()` 里兜底 make。
- `viewerState` 对 `Today` 只清 `Hours` / `IPs`，新 map 不含 IP，保留。
- **国家数据库加载条件**：`geoWanted()` 改为 `访问控制填了国家 || 有任一站点启用`，即日常都会下载并维护 `geoip.txt`。没有数据时国家记 `??`，面板显示「未知」。

测试（`daily_test.go`）：play 后 Countries / Players 计数；32 上限归「其他」；merge 相加；`playerName` 对照表。

## 3. 数据大屏

### 3.1 页面

- `web/dashboard.html`，`//go:embed`，路由 `GET /dashboard`，静态返回（同 `/export`，`no-store`、`noindex`）。页面自己调 `/api/dashboard`，401 时显示「请先登录面板」并链到 `/`。
- 深色固定配色（不跟随系统），16:9 网格布局，`min-width` 1200 时四列，窄屏自动单列。顶部有「全屏」按钮（`requestFullscreen`），右上角显示最后刷新时间。
- 统计页顶部加「打开大屏」链接（`target=_blank`），admin 和 viewer 都有。
- 不用图表库：折线 / 条形 / 热力图复用 index.html 里的 `lineChart` / `barList` / `heatMap`，抽到 `web/charts.js`（`//go:embed`，路由 `GET /charts.js`），index.html 和 dashboard.html 都 `<script src>` 引用。

### 3.2 接口 `GET /api/dashboard`（`authView`）

一次返回大屏全部数据，每 10 秒拉一次（页面侧 `setInterval`）：

```json
{
  "role": "admin|viewer",
  "now": 1730700000,
  "today":  {"plays": 0, "ips": 0, "bytes": 0},
  "week":   {"plays": 0, "ips": 0, "bytes": 0},
  "days":   ["2026-10-29", "..."],                 // 7 天
  "plays":  [0, 0, 0, 0, 0, 0, 0],                // 每日开播
  "bytes":  [0, 0, 0, 0, 0, 0, 0],
  "heat":   [[24 个], ...],                        // 每天 24 小时，和 days 对齐
  "sites_today": [{"name": "A 服", "plays": 0, "bytes": 0}],
  "countries": [{"code": "CN", "name": "中国", "plays": 0}],   // 7 天 Top 10
  "players":   [{"name": "SenPlayer", "plays": 0}],            // 7 天 Top 10
  "realtime":  {"online": 0, "series": [60 个每分钟字节]},     // 本机 Stats 的在线 IP 数与 60 分钟流量
  "nodes":     [{"name": "gv-jp", "online": true, "plays_today": 0}]  // 仅主节点
}
```

- 数据源：`mergedDaily(7)` 聚合；`realtime` 来自各站点 `Stats.series()` 与 `connIPs()` 求和（主节点再加 `statsSnapshot()`）；`nodes` 来自 `cluster.reports`（24 小时内有上报即 online）。
- viewer 和 admin 返回同样内容（里面没有 IP 明细）；viewer 过滤停用站点，与 `/api/stats` 一致。
- 国家代码 → 中文名用 `geo.go` 里一张小表（Top 60 常见国家，其余显示代码）。

### 3.3 面板布局（从上到下）

1. 顶栏：标题、今天开播 / 7 天开播 / 今天流量 / 7 天流量 / 在线 IP 五个大数字。
2. 左：7 天每日开播折线；右：实时 60 分钟流量曲线。
3. 整行：7 天 × 24 小时热力图（新增星期标注、图例、悬停数字，格内不显示数字）。
4. 四列：今天各站点开播 TOP 5 条形、7 天国家分布 TOP 10 条形、播放器排行 TOP 10 条形、节点状态卡片（仅主节点，从节点 / 单机显示 7 天各站点流量）。

数字刷新沿用 index.html 的平滑过渡。

### 3.4 热力图顺带增强（统计页 + 大屏共用 `heatMap`）

行标改为「11-04 二」，底部加浅→深图例，热力图上方一行各站点 7 天开播总计 chip。

### 3.5 测试

- `dashboard_test.go`：admin / viewer 都 200，未登录 401；viewer 看不到停用站点；countries / players 排序与 Top 10 截断；主节点合并从节点上报的 Countries / Players。

## 4. 不做

- 播放明细流水、省份级地理（ip-api）、Cloudflare 相关面板、3D 地球。
- 只读账号用户系统；申请人身份只记 IP / UA。
- 自动建站点。

## 5. 文件清单

| 文件 | 改动 |
| --- | --- |
| `config.go` | `SiteRequests`、`SiteRequest`、`sameHost` |
| `request.go` / `request_test.go` | 新建：申请 CRUD、去重、清理、通知 |
| `daily.go` / `daily_test.go` | `Countries` / `Players`、`playerName`、merge |
| `proxy.go` | `play()` 传 UA |
| `geo.go` | `geoWanted` 放宽、国家中文名表 |
| `cluster.go` | `apply()` 清 `SiteRequests` |
| `admin.go` / `viewer.go` | 路由、`pending_requests`、`/dashboard`、`/charts.js` |
| `dashboard.go` / `dashboard_test.go` | 新建：`/api/dashboard` |
| `web/index.html` | 申请弹窗与列表、徽标、预填、「打开大屏」、热力图增强、引用 charts.js |
| `web/charts.js` | 新建：从 index.html 抽出的三个图表函数 |
| `web/dashboard.html` | 新建 |
| `main.go` | embed 新文件 |
| `README.md` / `docs/配置手册.md` | 功能清单与 API 补两条 |
