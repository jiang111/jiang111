# 站点申请审核 + 数据大屏 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 只读账号能提交站点申请、管理员审核后预填添加；新增独立 `/dashboard` 大屏页，带国家分布与播放器排行。

**Architecture:** 申请记录放 `Config.SiteRequests`，走现有 `m.save()`，主节点独有。每日统计 `DayStat` 加 `Countries` / `Players` 两张 map，随现有上报与合并路径流动。大屏是一个静态嵌入页 + 一个聚合接口 `/api/dashboard`，图表函数从 `index.html` 抽到 `web/charts.js` 两页共用。

**Tech Stack:** Go 标准库（无第三方依赖）、原生 JS、`//go:embed`。

**Spec:** `docs/superpowers/specs/2026-11-04-site-requests-dashboard-design.md`

## Global Constraints

- 不引入任何 Go 第三方依赖和前端库（`go.mod` 只有 `module` 与 `go` 行）。
- 全部文案中文，注释中文；代码标识符英文。
- 每个任务结束 `gofmt -l . && go vet ./... && go test ./...` 全绿；并发相关改动加 `-race -count=3`。
- 不把真实上游地址、密码、令牌写进仓库或测试（测试用 `example.net` 域名）。
- `SiteRequests`、`ViewerPasswords` 等本机字段**不同步、不导出**（`exportConfig` 是白名单，自动排除；`cluster.apply()` 要主动清）。
- 修改功能后同步 `README.md` 与 `docs/配置手册.md`。
- 开工前先切分支：`git checkout -b claude/site-requests-dashboard`（仓库惯例是 `claude/*` 分支走 PR 合入 master）。
- 每条 `git commit` 末尾带两行 trailer（下文每个提交命令都已写上）：
  `Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>` 和 `Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC`。

## Review Focus

1. 只读账号提交申请时填的上游是 `1.1.1.1:8096`（无协议、IP + 端口）→ 应规范化为 `http://1.1.1.1:8096` 并与现有站点同 host:port 去重，不能因为协议缺失直接报错或漏判。→ Task 3 测试 `TestSiteRequestDedup` 覆盖。
2. 从节点上提交或审核申请 → 审核必须 409；提交在从节点上没有意义（viewer 密码会被清），也返回 409。→ Task 3 测试覆盖。
3. 旧 `daily.json`（没有 `countries` / `players` 字段）启动后第一次 `play()` → 不能 nil map panic。→ Task 1 `TestDailyLoadOldFormat`。
4. 国家数据库未下载（`m.geo` 为 nil）时播放 → 国家记 `??`，大屏显示「未知」，不能空字符串当 key 或崩。→ Task 1 / Task 4 测试。
5. 大屏页面未登录直接打开 → `/dashboard` 返回 HTML，`/api/dashboard` 返回 401，页面显示「请先登录面板」链接到 `/`，不进入 10 秒轮询报错风暴。→ Task 4 测试 401；Task 6 页面 401 时停止定时器。

---

### Task 1: DayStat 增加国家 / 播放器维度

**Files:**
- Modify: `daily.go`（`DayStat`、`dayAcc`、`acc`、`play`、`export`、`mergedDaily`）
- Test: `daily_test.go`

**Interfaces:**
- Consumes: 无。
- Produces:
  - `func (d *dailyStore) play(site, ip, item, cc, ua string)`（原 3 参改 5 参）。
  - `func playerName(ua string) string`。
  - `DayStat.Countries map[string]int64`、`DayStat.Players map[string]int64`。
  - `func addCounts(dst, src map[string]int64) map[string]int64`（合并相加，Task 4 也用）。
  - `const dailyMaxKeys = 32`。

- [ ] **Step 1: 写失败测试**

在 `daily_test.go` 末尾追加：

```go
func TestPlayerName(t *testing.T) {
	cases := map[string]string{
		"SenPlayer/6.2.1 (iPhone; iOS 18.0; Scale/3.00)":                "SenPlayer",
		"Infuse-Direct/7.8":                                              "Infuse",
		"Forward/1.2 CFNetwork":                                          "Forward",
		"VidHub/1.5.0":                                                   "VidHub",
		"Hills/2.0":                                                      "Hills",
		"Yamby/1.0":                                                      "Yamby",
		"Fileball/2.5":                                                   "Fileball",
		"Rex/0.9":                                                        "Rex",
		"Mozilla/5.0 (Windows NT 10.0) Chrome/120 Safari/537.36":        "Emby Web",
		"Emby/3.3.0 (Linux;Android 13) ExoPlayerLib/2.18":              "Emby Android",
		"Emby/2.2.5 (iPhone; iOS 17.0)":                                 "Emby iOS",
		"Emby/3.1 (Linux;Android 11; AndroidTV)":                        "Emby TV",
		"Emby/1.0 (Apple TV; tvOS 17)":                                  "Emby TV",
		"Jellyfin Mobile/1.0":                                           "Jellyfin",
		"MyWeirdPlayer/9.9 (something)":                                 "MyWeirdPlayer",
		"":                                                              "未知",
		strings.Repeat("A", 60):                                         strings.Repeat("A", 24),
	}
	for ua, want := range cases {
		if got := playerName(ua); got != want {
			t.Errorf("playerName(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestDailyCountriesPlayers(t *testing.T) {
	d := newDailyStore()
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.Local)
	d.now = func() time.Time { return now }
	d.play("s1", "1.1.1.1", "100", "CN", "SenPlayer/6.2")
	d.play("s1", "1.1.1.1", "100", "CN", "SenPlayer/6.2") // 30 分钟内同一部不重复计
	d.play("s1", "2.2.2.2", "100", "", "Infuse/7")         // 没有国家数据 → ??
	out := d.export(1)[dayOf(now)]["s1"]
	if out.Countries["CN"] != 1 || out.Countries["??"] != 1 || len(out.Countries) != 2 {
		t.Fatalf("countries = %v", out.Countries)
	}
	if out.Players["SenPlayer"] != 1 || out.Players["Infuse"] != 1 {
		t.Fatalf("players = %v", out.Players)
	}
	// 超过 32 个 key 归入「其他」
	for i := 0; i < 40; i++ {
		d.play("s2", "3.3.3.3", strconv.Itoa(i), "C"+strconv.Itoa(i), "P"+strconv.Itoa(i)+"/1")
	}
	s2 := d.export(1)[dayOf(now)]["s2"]
	if len(s2.Countries) != dailyMaxKeys+1 || s2.Countries["其他"] != 40-dailyMaxKeys {
		t.Fatalf("countries cap: len=%d other=%d", len(s2.Countries), s2.Countries["其他"])
	}
	if len(s2.Players) != dailyMaxKeys+1 || s2.Players["其他"] != 40-dailyMaxKeys {
		t.Fatalf("players cap: len=%d other=%d", len(s2.Players), s2.Players["其他"])
	}
	// export 返回的是副本，改它不影响内部
	out.Countries["CN"] = 99
	if d.export(1)[dayOf(now)]["s1"].Countries["CN"] != 1 {
		t.Fatal("export must copy maps")
	}
}

func TestAddCounts(t *testing.T) {
	got := addCounts(nil, map[string]int64{"CN": 2})
	got = addCounts(got, map[string]int64{"CN": 3, "JP": 1})
	if got["CN"] != 5 || got["JP"] != 1 || len(got) != 2 {
		t.Fatalf("addCounts = %v", got)
	}
	if addCounts(nil, nil) != nil {
		t.Fatal("nil + nil should stay nil")
	}
}

func TestDailyLoadOldFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daily.json")
	// 旧版文件：没有 countries / players
	old := `{"2026-11-04":{"s1":{"plays":1,"bytes":0,"ips":{"1.1.1.1":true},"hours":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0]}}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newDailyStore()
	d.now = func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.Local) }
	d.load(path)
	d.play("s1", "2.2.2.2", "100", "CN", "SenPlayer/6") // 不能 panic
	if d.export(1)["2026-11-04"]["s1"].Players["SenPlayer"] != 1 {
		t.Fatal("play on loaded old record should count")
	}
}
```

把 `daily_test.go` 里原有 `d.play("s1", "1.1.1.1", "100")` 等 3 参调用全部改为 5 参：追加 `, "CN", testUA`。
import 补 `"os"`、`"path/filepath"`、`"strconv"`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./... -run 'TestPlayerName|TestDailyCountriesPlayers|TestAddCounts|TestDailyLoadOldFormat' 2>&1 | head -20`
Expected: 编译错误 `undefined: playerName` / `too many arguments in call to d.play`。

- [ ] **Step 3: 实现**

`daily.go` 改动：

```go
const (
	dailyKeep    = 30
	dailyMaxIPs  = 5000
	dailyMaxKeys = 32 // 国家 / 播放器各最多记这么多种，其余归「其他」
	playDedup    = 30 * time.Minute
)

type DayStat struct {
	Plays     int64            `json:"plays"`
	IPs       int              `json:"ips"`
	Bytes     int64            `json:"bytes"`
	Hours     [24]int64        `json:"hours"`               // 每小时开始播放的次数（热力图）
	Last      int64            `json:"last,omitempty"`      // 最后一次开始播放的时间
	Countries map[string]int64 `json:"countries,omitempty"` // 国家代码 → 开始播放次数（没有国家数据时记 ??）
	Players   map[string]int64 `json:"players,omitempty"`   // 播放器名 → 开始播放次数
}

type dayAcc struct {
	Plays     int64            `json:"plays"`
	Bytes     int64            `json:"bytes"`
	IPs       map[string]bool  `json:"ips"`
	Hours     [24]int64        `json:"hours"`
	Last      int64            `json:"last,omitempty"`
	Countries map[string]int64 `json:"countries,omitempty"`
	Players   map[string]int64 `json:"players,omitempty"`
}
```

`play`：

```go
// play 记一次开始播放（PlaybackInfo）。cc 是客户端 IP 的国家代码（没有数据传空），ua 是 User-Agent。
func (d *dailyStore) play(site, ip, item, cc, ua string) {
	now := d.clock()
	k := site + "|" + ip + "|" + item
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.lastPlay[k]; ok && now.Sub(t) < playDedup {
		return
	}
	d.lastPlay[k] = now
	if len(d.lastPlay) > 50000 {
		for key, t := range d.lastPlay {
			if now.Sub(t) >= playDedup {
				delete(d.lastPlay, key)
			}
		}
	}
	a := d.acc(dayOf(now), site)
	a.Plays++
	a.Hours[now.Hour()]++
	a.Last = now.Unix()
	if cc == "" {
		cc = "??"
	}
	a.Countries = bump(a.Countries, cc)
	a.Players = bump(a.Players, playerName(ua))
}

// bump 给 m[k] 加一；种类超过 dailyMaxKeys 时新 key 记到「其他」。
func bump(m map[string]int64, k string) map[string]int64 {
	if m == nil {
		m = map[string]int64{}
	}
	if _, ok := m[k]; !ok && len(m) >= dailyMaxKeys {
		k = "其他"
	}
	m[k]++
	return m
}

// addCounts 把 src 逐 key 加到 dst 上（dst 可为 nil）。
func addCounts(dst, src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]int64, len(src))
	}
	for k, v := range src {
		dst[k] += v
	}
	return dst
}

// playerName 把 User-Agent 归一成播放器名字，面板统计用。
func playerName(ua string) string {
	l := strings.ToLower(strings.TrimSpace(ua))
	if l == "" {
		return "未知"
	}
	for _, p := range playerNames {
		if strings.Contains(l, p.sub) {
			return p.name
		}
	}
	if strings.Contains(l, "emby") {
		switch {
		case strings.Contains(l, "tv"): // AndroidTV / tvOS / Apple TV
			return "Emby TV"
		case strings.Contains(l, "iphone"), strings.Contains(l, "ipad"), strings.Contains(l, "ios"):
			return "Emby iOS"
		case strings.Contains(l, "android"):
			return "Emby Android"
		}
		return "Emby"
	}
	if strings.HasPrefix(l, "mozilla/") {
		return "Emby Web"
	}
	name := ua
	if i := strings.IndexAny(name, "/ ("); i > 0 {
		name = name[:i]
	}
	if r := []rune(name); len(r) > 24 {
		name = string(r[:24])
	}
	return name
}

var playerNames = []struct{ sub, name string }{
	{"senplayer", "SenPlayer"}, {"infuse", "Infuse"}, {"forward", "Forward"}, {"vidhub", "VidHub"},
	{"hills", "Hills"}, {"yamby", "Yamby"}, {"fileball", "Fileball"}, {"rex/", "Rex"},
	{"xiaohuan", "小幻影视"}, {"baomihua", "爆米花"}, {"bmh/", "爆米花"}, {"eplayerx", "EplayerX"},
	{"jellyfin", "Jellyfin"},
}
```

> 注意顺序：`rex/` 带斜杠，避免 `ExoPlayerLib` 之类误命中。先查表再查 emby 关键字（SenPlayer 的 UA 里也可能含 Emby）。

`export` 里复制 map：

```go
out[day][site] = DayStat{Plays: a.Plays, IPs: len(a.IPs), Bytes: a.Bytes, Hours: a.Hours, Last: a.Last,
	Countries: maps.Clone(a.Countries), Players: maps.Clone(a.Players)}
```
import 加 `"maps"`。

`mergedDaily` 合并里追加两行：

```go
cur.Countries = addCounts(cur.Countries, v.Countries)
cur.Players = addCounts(cur.Players, v.Players)
```

- [ ] **Step 4: 修 `proxy.go` 调用点，让编译过**

`proxy.go` 约 510 行：

```go
if item := playItem(rc.matchPath); item != "" {
	s.m.daily.play(s.cfg.ID, ip, item, s.m.geoLookupStr(ip), r.Header.Get("User-Agent"))
}
```

全仓 `grep -n '\.play(' *_test.go`，其他测试里 3 参调用都补成 `, "CN", testUA`。

- [ ] **Step 5: 跑测试**

Run: `gofmt -l . ; go vet ./... && go test ./...`
Expected: 全 PASS，`gofmt -l` 无输出。

- [ ] **Step 6: 提交**

```bash
git add daily.go daily_test.go proxy.go
git commit -m "emby-proxy: 每日统计记录国家与播放器" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 2: 国家数据常驻 + 国家中文名

**Files:**
- Modify: `geo.go`（`geoWanted`、新增 `countryName`）
- Test: `geo_test.go`（已有则追加，没有则新建）

**Interfaces:**
- Produces: `func countryName(cc string) string`（Task 4 用）。

- [ ] **Step 1: 写失败测试**

```go
func TestCountryName(t *testing.T) {
	for cc, want := range map[string]string{"CN": "中国", "HK": "香港", "JP": "日本", "US": "美国", "??": "未知", "ZZ": "ZZ", "": "未知"} {
		if got := countryName(cc); got != want {
			t.Errorf("countryName(%q) = %q, want %q", cc, got, want)
		}
	}
}

func TestGeoWantedWithSites(t *testing.T) {
	m := NewManager(filepath.Join(t.TempDir(), "config.json"), &Config{Secret: "s"})
	if m.geoWanted() {
		t.Fatal("no sites, no acl → not wanted")
	}
	m.mu.Lock()
	m.cfg.Sites = []*Site{{ID: "s1", Name: "A", Enabled: false, Upstream: "https://a.example.net"}}
	m.mu.Unlock()
	if m.geoWanted() {
		t.Fatal("disabled site → not wanted")
	}
	m.mu.Lock()
	m.cfg.Sites[0].Enabled = true
	m.mu.Unlock()
	if !m.geoWanted() {
		t.Fatal("enabled site → wanted")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./... -run 'TestCountryName|TestGeoWantedWithSites'`
Expected: `undefined: countryName`；第二个测试 enabled site 分支 Fatal。

- [ ] **Step 3: 实现**

`geo.go`：

```go
// geoWanted 判断要不要国家数据：访问控制里填了国家，或有启用的站点（统计页按国家分布）。
func (m *Manager) geoWanted() bool {
	if a := m.acl.Load(); a != nil && a.cfg.Mode != "off" && len(a.cfg.Countries) > 0 {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.cfg.Sites {
		if s.Enabled {
			return true
		}
	}
	return false
}

// countryName 把两位国家代码变成中文名；不认识的原样返回。
func countryName(cc string) string {
	if cc == "" || cc == "??" {
		return "未知"
	}
	if n, ok := countryNames[cc]; ok {
		return n
	}
	return cc
}

var countryNames = map[string]string{
	"CN": "中国", "HK": "香港", "TW": "台湾", "MO": "澳门", "JP": "日本", "KR": "韩国", "SG": "新加坡", "US": "美国",
	"GB": "英国", "DE": "德国", "FR": "法国", "NL": "荷兰", "RU": "俄罗斯", "CA": "加拿大", "AU": "澳大利亚", "NZ": "新西兰",
	"MY": "马来西亚", "TH": "泰国", "VN": "越南", "ID": "印度尼西亚", "PH": "菲律宾", "IN": "印度", "AE": "阿联酋", "TR": "土耳其",
	"BR": "巴西", "IT": "意大利", "ES": "西班牙", "SE": "瑞典", "FI": "芬兰", "NO": "挪威", "DK": "丹麦", "PL": "波兰",
	"UA": "乌克兰", "KZ": "哈萨克斯坦", "MN": "蒙古", "KH": "柬埔寨", "MM": "缅甸", "LA": "老挝", "MX": "墨西哥", "AR": "阿根廷",
	"CL": "智利", "ZA": "南非", "EG": "埃及", "SA": "沙特阿拉伯", "IL": "以色列", "IR": "伊朗", "PK": "巴基斯坦", "BD": "孟加拉国",
	"LK": "斯里兰卡", "NP": "尼泊尔", "CH": "瑞士", "AT": "奥地利", "BE": "比利时", "IE": "爱尔兰", "PT": "葡萄牙", "CZ": "捷克",
	"HU": "匈牙利", "RO": "罗马尼亚", "GR": "希腊", "LU": "卢森堡", "BG": "保加利亚", "RS": "塞尔维亚", "HR": "克罗地亚", "SK": "斯洛伐克",
}
```

> `geoWanted` 现在会拿 `m.mu.RLock`。调用方 `geoTick` 在独立 goroutine 里（`geoLoop`、`admin_access.go:62` 的 `go m.geoTick`），不持有 `m.mu`，不会死锁。确认一下没有别的调用方在持锁状态下调它：`grep -n geoWanted *.go`。

`admin_access.go:62` 的即时触发改成只在访问控制填了国家时才踢一下，站点带来的需求交给 `geoLoop` 每分钟自己处理——否则测试里每次 `PUT /api/access` 都会真的去下载 RIR 数据：

```go
if len(c.Countries) > 0 && c.Mode != "off" {
	go m.geoTick(time.Now())
}
```

- [ ] **Step 4: 跑测试**

Run: `go vet ./... && go test ./... -race -count=3 -run 'Geo|Access'`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add geo.go geo_test.go
git commit -m "emby-proxy: 有启用站点即维护国家数据；国家中文名表" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 3: 站点申请（数据、接口、去重、通知、清理）

**Files:**
- Modify: `config.go`（`Config.SiteRequests`、`SiteRequest`）
- Create: `request.go`、`request_test.go`
- Modify: `admin.go`（路由；`state()` 和 `viewerState()` 加 `site_requests`）
- Modify: `cluster.go:359`（`apply()` 清空）

**Interfaces:**
- Consumes: `siteLines`（lines.go）、`normalizeSite`（config.go，补协议、去重备用线路）、`parseUpstream`（proxy.go）、`clientIP`（proxy.go）、`m.notify`（notify.go）、`randHex`。
- Produces:
  - `type SiteRequest struct`（见下）。
  - `func lineHosts(upstream string, backups []string) (map[string]bool, error)`。
  - `func (m *Manager) requestList(viewer bool) []SiteRequest`（新的在前；viewer 去掉 IP / UA）。
  - `func pruneRequests(reqs []*SiteRequest, now time.Time) []*SiteRequest`。
  - 路由：`POST /api/site-requests`、`PUT /api/site-requests/{id}`、`DELETE /api/site-requests/{id}`。
  - `/api/state` 响应多一个顶层字段 `site_requests []SiteRequest`（admin 全量，viewer 不含 ip / ua，从节点为空数组）。列表随 3 秒轮询一起来，不另开 GET 接口。

- [ ] **Step 1: 写失败测试**

新建 `request_test.go`：

```go
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func requestSetup(t *testing.T) (*Manager, *httptest.Server, *http.Cookie, *http.Cookie) {
	cfg := &Config{Sites: []*Site{{ID: "s1", Name: "A服", Enabled: true, Upstream: "https://a.example.net",
		Backups: []string{"http://1.1.1.1:8096"}, Mode: "path", Path: "a"}}}
	m, srv, admin := newAdmin(t, cfg)
	if code, out := adminDo(t, srv, admin, "PUT", "/api/viewers", `{"passwords":["view123"]}`, csrfHeader, "1"); code != 200 {
		t.Fatal(out)
	}
	return m, srv, admin, adminLogin(t, srv.URL, "view123")
}

func TestSiteRequestFlow(t *testing.T) {
	m, srv, admin, viewer := requestSetup(t)
	// 通知走测试 Telegram
	var sent atomic.Int32
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1); w.Write([]byte(`{"ok":true}`)) }))
	defer tg.Close()
	old := telegramAPI
	telegramAPI = tg.URL
	defer func() { telegramAPI = old }()
	m.mu.Lock()
	m.cfg.Keepalive = &KeepaliveConfig{TelegramToken: "t", TelegramChat: "c"}
	m.mu.Unlock()

	// 只读账号提交
	code, out := adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"B服","upstream":"https://b.example.net","backups":["https://b2.example.net",""]}`, csrfHeader, "1")
	if code != 200 || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("submit: %d %s", code, out)
	}
	deadline := time.Now().Add(2 * time.Second)
	for sent.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if sent.Load() != 1 {
		t.Fatal("submit should notify once")
	}
	// 列表随 /api/state 返回：viewer 看不到 ip / ua，admin 看得到
	stateReqs := func(c *http.Cookie) ([]SiteRequest, string) {
		_, out := adminDo(t, srv, c, "GET", "/api/state", "")
		var st struct {
			Reqs []SiteRequest `json:"site_requests"`
		}
		json.Unmarshal([]byte(out), &st)
		return st.Reqs, out
	}
	vlist, vout := stateReqs(viewer)
	if len(vlist) != 1 || vlist[0].Name != "B服" || vlist[0].IP != "" || vlist[0].UA != "" || strings.Contains(vout, `"ua":`) {
		t.Fatalf("viewer list: %s", vout)
	}
	list, aout := stateReqs(admin)
	if len(list) != 1 || list[0].Status != "pending" || len(list[0].Backups) != 1 || list[0].IP == "" || list[0].UA == "" {
		t.Fatalf("admin list = %+v", list)
	}
	if list[0].Upstream != "https://b.example.net" {
		t.Fatalf("upstream should be normalized: %q", list[0].Upstream)
	}
	id := list[0].ID
	// viewer 不能审核
	if code, _ := adminDo(t, srv, viewer, "PUT", "/api/site-requests/"+id, `{"action":"approve"}`, csrfHeader, "1"); code != 403 {
		t.Fatalf("viewer review should be 403, got %d", code)
	}
	// 拒绝带原因
	if code, out := adminDo(t, srv, admin, "PUT", "/api/site-requests/"+id, `{"action":"reject","reason":"线路不通"}`, csrfHeader, "1"); code != 200 {
		t.Fatal(out)
	}
	list, aout = stateReqs(admin)
	if list[0].Status != "rejected" || list[0].Reason != "线路不通" || list[0].Decided == 0 {
		t.Fatalf("after reject: %s", aout)
	}
	// 再提交一条并通过：返回预填内容；新的排在前面
	adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"C服","upstream":"c.example.net:8096"}`, csrfHeader, "1")
	list, _ = stateReqs(admin)
	if len(list) != 2 || list[0].Name != "C服" || list[0].Upstream != "http://c.example.net:8096" {
		t.Fatalf("order / normalize: %+v", list)
	}
	var cid string
	for _, q := range list {
		if q.Name == "C服" {
			cid = q.ID
		}
	}
	code, out = adminDo(t, srv, admin, "PUT", "/api/site-requests/"+cid, `{"action":"approve"}`, csrfHeader, "1")
	if code != 200 || !strings.Contains(out, `"upstream":"http://c.example.net:8096"`) || !strings.Contains(out, `"name":"C服"`) {
		t.Fatalf("approve: %d %s", code, out)
	}
	// 删除
	if code, _ := adminDo(t, srv, admin, "DELETE", "/api/site-requests/"+cid, "", csrfHeader, "1"); code != 200 {
		t.Fatal("delete")
	}
	// 落盘
	cfg, _, err := LoadConfig(m.path)
	if err != nil || len(cfg.SiteRequests) != 1 || cfg.SiteRequests[0].Status != "rejected" {
		t.Fatalf("persisted: %v %+v", err, cfg.SiteRequests)
	}
}

func TestSiteRequestDedup(t *testing.T) {
	_, srv, _, viewer := requestSetup(t)
	// 命中现有站点的备用线路（无协议、IP + 端口）
	code, out := adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"X","upstream":"1.1.1.1:8096"}`, csrfHeader, "1")
	if code != 200 || !strings.Contains(out, `"exists":true`) || !strings.Contains(out, "A服") {
		t.Fatalf("exists: %d %s", code, out)
	}
	// 命中现有站点主线路（备用线路里写）
	if _, out := adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"X","upstream":"https://new.example.net","backups":["https://a.example.net/"]}`, csrfHeader, "1"); !strings.Contains(out, `"exists":true`) {
		t.Fatalf("backup hits site: %s", out)
	}
	// 新申请
	adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"旧名","upstream":"https://d.example.net"}`, csrfHeader, "1")
	// 同线路再提交 → 覆盖
	_, out = adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"新名","upstream":"https://D.example.net:443","backups":["https://d2.example.net"]}`, csrfHeader, "1")
	if !strings.Contains(out, `"replaced":true`) || !strings.Contains(out, "旧名") {
		t.Fatalf("replace: %s", out)
	}
	_, st := adminDo(t, srv, viewer, "GET", "/api/state", "")
	if strings.Count(st, `"created"`) != 1 || !strings.Contains(st, "新名") || strings.Contains(st, "旧名") {
		t.Fatalf("should be one replaced request: %s", st)
	}
	// 校验
	for _, body := range []string{`{"name":"","upstream":"https://e.example.net"}`, `{"name":"E","upstream":"not a url"}`,
		`{"name":"` + strings.Repeat("长", 41) + `","upstream":"https://e.example.net"}`,
		`{"name":"E","upstream":"https://e.example.net","backups":["a","b","c","d","e","f","g","h","i"]}`} {
		if code, _ := adminDo(t, srv, viewer, "POST", "/api/site-requests", body, csrfHeader, "1"); code != 400 {
			t.Fatalf("%s should be 400, got %d", body, code)
		}
	}
}

func TestSiteRequestOnNode(t *testing.T) {
	cfg := &Config{Cluster: ClusterConfig{Role: "node", MasterURL: "https://master.example.net", Token: "tok"}}
	_, srv, admin := newAdmin(t, cfg)
	if code, _ := adminDo(t, srv, admin, "POST", "/api/site-requests", `{"name":"X","upstream":"https://x.example.net"}`, csrfHeader, "1"); code != 409 {
		t.Fatalf("submit on node should be 409, got %d", code)
	}
	if code, _ := adminDo(t, srv, admin, "PUT", "/api/site-requests/abcd", `{"action":"approve"}`, csrfHeader, "1"); code != 409 {
		t.Fatalf("review on node should be 409, got %d", code)
	}
}

func TestPruneRequests(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	old := now.Add(-91 * 24 * time.Hour).Unix()
	reqs := []*SiteRequest{
		{ID: "1", Status: "pending", Created: old},
		{ID: "2", Status: "approved", Created: old, Decided: old},
		{ID: "3", Status: "rejected", Created: old, Decided: now.Add(-10 * 24 * time.Hour).Unix()},
	}
	got := pruneRequests(reqs, now)
	if len(got) != 2 || got[0].ID != "1" || got[1].ID != "3" {
		t.Fatalf("prune = %+v", got)
	}
}

func TestSiteRequestPendingCap(t *testing.T) {
	m, srv, _, viewer := requestSetup(t)
	m.mu.Lock()
	for i := 0; i < maxPendingRequests; i++ {
		m.cfg.SiteRequests = append(m.cfg.SiteRequests, &SiteRequest{ID: randHex(4), Name: "n", Upstream: "https://x" + randHex(3) + ".example.net", Status: "pending", Created: time.Now().Unix()})
	}
	m.mu.Unlock()
	if code, _ := adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"Y","upstream":"https://y.example.net"}`, csrfHeader, "1"); code != 429 {
		t.Fatalf("over cap should be 429, got %d", code)
	}
}
```

> `telegramAPI` 是 `keepalive.go:764` 的包级变量，测试替换。`newAdmin` 来自 `proxy_test.go:561`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./... -run 'SiteRequest|PruneRequests' 2>&1 | head`
Expected: `undefined: SiteRequest` 等编译错误。

- [ ] **Step 3: 数据结构**

`config.go` 的 `Config` 末尾加：

```go
	// 只读账号提交的站点申请（见 request.go）。只在本机，不同步、不导出
	SiteRequests []*SiteRequest `json:"site_requests,omitempty"`
```

新建 `request.go`：

```go
package main

import (
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 站点申请：只读账号（朋友 / 合租的人）在面板上提交想加的 Emby 地址，管理员审核。
// 通过后不自动建站点，而是打开「添加站点」弹窗预填名称和线路，端口、访问密钥由管理员补。
// 记录只在主节点（和只读密码一样不同步、不导出）；已处理的 90 天后自动清，待审核的不清。

const (
	maxPendingRequests = 200 // 待审核上限，防刷
	requestKeep        = 90 * 24 * time.Hour
	maxRequestName     = 40
)

type SiteRequest struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Upstream string   `json:"upstream"`
	Backups  []string `json:"backups,omitempty"`
	Status   string   `json:"status"` // pending | approved | rejected
	Reason   string   `json:"reason,omitempty"`
	IP       string   `json:"ip,omitempty"`
	UA       string   `json:"ua,omitempty"`
	Created  int64    `json:"created"`
	Decided  int64    `json:"decided,omitempty"`
}

// lineHosts 返回主线路和备用线路规范化后的 host:port 集合（去重用）。主线路不合法时返回错误。
func lineHosts(upstream string, backups []string) (map[string]bool, error) {
	ls, err := siteLines(Site{Upstream: upstream, Backups: backups})
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ls))
	for _, ln := range ls {
		out[strings.ToLower(ln.host)+":"+ln.port] = true
	}
	return out, nil
}

func hostsOverlap(a, b map[string]bool) bool {
	for h := range a {
		if b[h] {
			return true
		}
	}
	return false
}

// pruneRequests 去掉处理完超过 90 天的记录。
func pruneRequests(reqs []*SiteRequest, now time.Time) []*SiteRequest {
	cut := now.Add(-requestKeep).Unix()
	return slices.DeleteFunc(slices.Clone(reqs), func(q *SiteRequest) bool {
		return q.Status != "pending" && q.Decided > 0 && q.Decided < cut
	})
}

// requestList 返回申请列表（新的在前），给 /api/state 用。调用方需持有 m.mu（读锁即可）。viewer 去掉提交者 IP / UA。
func (m *Manager) requestList(viewer bool) []SiteRequest {
	out := make([]SiteRequest, 0, len(m.cfg.SiteRequests))
	for _, q := range m.cfg.SiteRequests {
		c := *q
		if viewer {
			c.IP, c.UA = "", ""
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(x, y SiteRequest) int { return int(y.Created - x.Created) })
	return out
}

// pruneLocked 清掉过期的已处理申请。调用方需持有 m.mu 写锁。
func (m *Manager) pruneRequestsLocked() {
	if n := pruneRequests(m.cfg.SiteRequests, time.Now()); len(n) != len(m.cfg.SiteRequests) {
		m.cfg.SiteRequests = n
	}
}

// submitRequest：POST /api/site-requests {"name","upstream","backups":[]}（管理员和只读账号都可以）。
func (a *Admin) submitRequest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string   `json:"name"`
		Upstream string   `json:"upstream"`
		Backups  []string `json:"backups"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	// 和添加站点一样规范化：补协议（1.1.1.1:8096 → http://…）、去空白、备用线路去重
	tmp := Site{Name: body.Name, Upstream: body.Upstream, Backups: body.Backups}
	normalizeSite(&tmp)
	if n := utf8.RuneCountInString(tmp.Name); n == 0 || n > maxRequestName {
		writeErr(w, 400, "名称 1-40 个字")
		return
	}
	if len(tmp.Backups) > 8 {
		writeErr(w, 400, "备用线路最多 8 条")
		return
	}
	for _, b := range tmp.Backups {
		if _, err := parseUpstream(b); err != nil {
			writeErr(w, 400, "备用线路："+err.Error())
			return
		}
	}
	hosts, err := lineHosts(tmp.Upstream, tmp.Backups)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	body.Name, body.Upstream = tmp.Name, tmp.Upstream
	backups := tmp.Backups
	m := a.m
	now := time.Now().Unix()
	m.mu.Lock()
	m.pruneRequestsLocked()
	for _, s := range m.cfg.Sites {
		if hs, _ := lineHosts(s.Upstream, s.Backups); hostsOverlap(hosts, hs) {
			m.mu.Unlock()
			writeJSON(w, 200, map[string]any{"ok": false, "exists": true, "site": s.Name})
			return
		}
	}
	pending := 0
	for _, q := range m.cfg.SiteRequests {
		if q.Status != "pending" {
			continue
		}
		pending++
		if hs, _ := lineHosts(q.Upstream, q.Backups); hostsOverlap(hosts, hs) {
			old := q.Name
			q.Name, q.Upstream, q.Backups, q.IP, q.UA, q.Created = body.Name, body.Upstream, backups, clientIP(r), r.UserAgent(), now
			m.mu.Unlock()
			m.save()
			writeJSON(w, 200, map[string]any{"ok": true, "replaced": true, "name": old})
			return
		}
	}
	if pending >= maxPendingRequests {
		m.mu.Unlock()
		writeErr(w, http.StatusTooManyRequests, "待审核的申请太多，请稍后再试")
		return
	}
	m.cfg.SiteRequests = append(m.cfg.SiteRequests, &SiteRequest{ID: randHex(4), Name: body.Name, Upstream: body.Upstream, Backups: backups,
		Status: "pending", IP: clientIP(r), UA: r.UserAgent(), Created: now})
	m.mu.Unlock()
	m.save()
	m.notify("新站点申请\n" + body.Name + "\n" + body.Upstream)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// reviewRequest：PUT /api/site-requests/{id} {"action":"approve"} 或 {"action":"reject","reason":""}。
// approve 返回申请内容，前端据此预填「添加站点」。
func (a *Admin) reviewRequest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	if err := readJSON(r, &body); err != nil || (body.Action != "approve" && body.Action != "reject") {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if utf8.RuneCountInString(body.Reason) > 200 {
		writeErr(w, 400, "原因最多 200 字")
		return
	}
	id := r.PathValue("id")
	m := a.m
	m.mu.Lock()
	m.pruneRequestsLocked()
	var q *SiteRequest
	for _, x := range m.cfg.SiteRequests {
		if x.ID == id {
			q = x
		}
	}
	if q == nil {
		m.mu.Unlock()
		writeErr(w, 404, "申请不存在")
		return
	}
	q.Decided = time.Now().Unix()
	if body.Action == "approve" {
		q.Status, q.Reason = "approved", ""
	} else {
		q.Status, q.Reason = "rejected", strings.TrimSpace(body.Reason)
	}
	res := *q
	m.mu.Unlock()
	m.save()
	writeJSON(w, 200, map[string]any{"ok": true, "name": res.Name, "upstream": res.Upstream, "backups": res.Backups, "status": res.Status})
}

// deleteRequest：DELETE /api/site-requests/{id}。
func (a *Admin) deleteRequest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	m := a.m
	m.mu.Lock()
	n := len(m.cfg.SiteRequests)
	m.cfg.SiteRequests = slices.DeleteFunc(m.cfg.SiteRequests, func(q *SiteRequest) bool { return q.ID == id })
	found := len(m.cfg.SiteRequests) != n
	m.mu.Unlock()
	if !found {
		writeErr(w, 404, "申请不存在")
		return
	}
	m.save()
	writeJSON(w, 200, map[string]any{"ok": true})
}
```

> `siteLines` 的 `upLine.host` / `upLine.port` 由 `splitHP` 填好默认端口（lines.go:124），所以 `https://D.example.net:443` 和 `https://d.example.net` 得到同一个 key。

- [ ] **Step 4: 路由、state、同步清空、清理**

`admin.go` `Handler()` 里加：

```go
mux.HandleFunc("POST /api/site-requests", a.authView(a.nodeReadOnly(a.submitRequest)))
mux.HandleFunc("PUT /api/site-requests/{id}", a.auth(a.nodeReadOnly(a.reviewRequest)))
mux.HandleFunc("DELETE /api/site-requests/{id}", a.auth(a.nodeReadOnly(a.deleteRequest)))
```

`admin.go` `state()`：它已经持有 `m.mu.RLock` 在拼响应，`writeJSON` 的 map 里加 `"site_requests": m.requestList(false),`（`requestList` 不加锁，靠调用方的锁）。
`viewer.go` `viewerState()` 同样在持有 `m.mu.RLock()` 的 map 里加 `"site_requests": m.requestList(true),`。

`cluster.go:359` 改为：

```go
m.cfg.Accounts, m.cfg.ExportKey, m.cfg.ViewerPasswords, m.cfg.SiteRequests = nil, "", nil, nil // 站点账号、导出密码、只读账号、站点申请只在主节点
```

> 不要把清理塞进 `m.save()`：它是最常被调用的持久化入口，加写锁会改变它的契约（任何持读锁时走到 `save()` 的路径都会死锁）。清理只在三个申请接口开头持写锁时做。

- [ ] **Step 5: 跑测试**

Run: `gofmt -l . ; go vet ./... && go test ./... -race -count=2`
Expected: 全 PASS。`TestViewerAccount` 里 viewer 的 403 列表没变（`/api/site-requests` 不在里面），仍应 PASS。

- [ ] **Step 6: 提交**

```bash
git add config.go request.go request_test.go admin.go viewer.go cluster.go
git commit -m "emby-proxy: 站点申请与审核接口" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 4: 大屏数据接口 `/api/dashboard`

**Files:**
- Create: `dashboard.go`、`dashboard_test.go`
- Modify: `admin.go`（路由）

**Interfaces:**
- Consumes: `a.mergedDaily(n)`（daily.go）、`addCounts`、`countryName`、`m.stats[id].series()` / `connIPs()`（stats.go）、`a.cluster.statsSnapshot()`（report.go）、`roleOf`。
- Produces: `GET /api/dashboard`，JSON 结构见 spec 3.2；类型 `dashboardView`。

- [ ] **Step 1: 写失败测试**

```go
package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDashboardAPI(t *testing.T) {
	cfg := &Config{Sites: []*Site{
		{ID: "s1", Name: "A服", Enabled: true, Upstream: "https://a.example.net", Mode: "path", Path: "a"},
		{ID: "s2", Name: "停用", Enabled: false, Upstream: "https://b.example.net", Mode: "path", Path: "b"},
	}}
	m, srv, admin := newAdmin(t, cfg)
	adminDo(t, srv, admin, "PUT", "/api/viewers", `{"passwords":["view123"]}`, csrfHeader, "1")
	viewer := adminLogin(t, srv.URL, "view123")
	now := time.Now()
	m.daily.play("s1", "1.1.1.1", "100", "CN", "SenPlayer/6")
	m.daily.play("s1", "2.2.2.2", "101", "JP", "Infuse/7")
	m.daily.play("s1", "3.3.3.3", "102", "", "Infuse/7")
	m.daily.play("s2", "4.4.4.4", "103", "CN", "Hills/1")

	if code, _ := adminDo(t, srv, nil, "GET", "/api/dashboard", ""); code != 401 {
		t.Fatalf("anonymous should be 401, got %d", code)
	}
	code, out := adminDo(t, srv, admin, "GET", "/api/dashboard", "")
	if code != 200 {
		t.Fatal(out)
	}
	var v dashboardView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Role != "admin" || len(v.Days) != 7 || v.Days[6] != dayOf(now) || len(v.Heat) != 7 || len(v.Heat[6]) != 24 {
		t.Fatalf("shape: %+v", v)
	}
	if v.Today.Plays != 4 || v.Week.Plays != 4 || v.Plays[6] != 4 {
		t.Fatalf("admin plays: today=%d week=%d series=%v", v.Today.Plays, v.Week.Plays, v.Plays)
	}
	if v.Heat[6][now.Hour()] != 4 {
		t.Fatalf("heat: %v", v.Heat[6])
	}
	// 国家：CN 2、JP 1、未知 1，按次数降序，带中文名
	if len(v.Countries) != 3 || v.Countries[0].Code != "CN" || v.Countries[0].Name != "中国" || v.Countries[0].Plays != 2 {
		t.Fatalf("countries: %+v", v.Countries)
	}
	var unknown bool
	for _, c := range v.Countries {
		if c.Code == "??" && c.Name == "未知" && c.Plays == 1 {
			unknown = true
		}
	}
	if !unknown {
		t.Fatalf("missing unknown country: %+v", v.Countries)
	}
	if len(v.Players) != 3 || v.Players[0].Name != "Infuse" || v.Players[0].Plays != 2 {
		t.Fatalf("players: %+v", v.Players)
	}
	if len(v.SitesToday) != 2 || v.SitesToday[0].Name != "A服" || v.SitesToday[0].Plays != 3 {
		t.Fatalf("sites_today: %+v", v.SitesToday)
	}
	if len(v.Realtime.Series) != 60 {
		t.Fatalf("realtime series len = %d", len(v.Realtime.Series))
	}
	// 只读账号：过滤停用站点
	code, out = adminDo(t, srv, viewer, "GET", "/api/dashboard", "")
	if code != 200 {
		t.Fatal(out)
	}
	json.Unmarshal([]byte(out), &v)
	if v.Role != "viewer" || v.Today.Plays != 3 || len(v.SitesToday) != 1 || strings.Contains(out, "停用") {
		t.Fatalf("viewer view: %s", out)
	}
	for _, c := range v.Countries {
		if c.Code == "CN" && c.Plays != 1 {
			t.Fatalf("viewer CN should be 1: %+v", v.Countries)
		}
	}
}

func TestDashboardTopN(t *testing.T) {
	rows := topCounts(map[string]int64{"a": 1, "b": 5, "c": 3, "d": 5}, 3)
	if len(rows) != 3 || rows[0].Name != "b" || rows[1].Name != "d" || rows[2].Name != "c" {
		t.Fatalf("topCounts = %+v", rows)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./... -run 'Dashboard' 2>&1 | head`
Expected: `undefined: dashboardView`。

- [ ] **Step 3: 实现**

新建 `dashboard.go`：

```go
package main

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

// 数据大屏（/dashboard）用的聚合接口：一次返回 7 天的播放 / 流量 / 热力图、今天各站点、国家分布、播放器排行、
// 实时流量与节点状态。管理员和只读账号都能看（里面没有 IP 明细）；只读账号看不到停用的站点。

const dashboardDays = 7

type dashboardView struct {
	Role       string            `json:"role"`
	Now        int64             `json:"now"`
	Today      dashTotals        `json:"today"`
	Week       dashTotals        `json:"week"`
	Days       []string          `json:"days"`
	Plays      []int64           `json:"plays"`
	Bytes      []int64           `json:"bytes"`
	Heat       [][24]int64       `json:"heat"`
	SitesToday []dashSite        `json:"sites_today"`
	Countries  []dashCountry     `json:"countries"`
	Players    []dashCount       `json:"players"`
	Realtime   dashRealtime      `json:"realtime"`
	Nodes      []dashNode        `json:"nodes"` // 主节点为数组（可能为空），其它为 null
}

type dashTotals struct {
	Plays int64 `json:"plays"`
	IPs   int   `json:"ips"`
	Bytes int64 `json:"bytes"`
}
type dashSite struct {
	Name  string `json:"name"`
	Plays int64  `json:"plays"`
	Bytes int64  `json:"bytes"`
}
type dashCount struct {
	Name  string `json:"name"`
	Plays int64  `json:"plays"`
}
type dashCountry struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Plays int64  `json:"plays"`
}
type dashRealtime struct {
	Online int     `json:"online"`
	Series []int64 `json:"series"`
}
type dashNode struct {
	Name       string `json:"name"`
	Online     bool   `json:"online"`
	PlaysToday int64  `json:"plays_today"`
}

// topCounts 按次数降序取前 n 个（相同次数按名字）。
func topCounts(m map[string]int64, n int) []dashCount {
	out := make([]dashCount, 0, len(m))
	for k, v := range m {
		out = append(out, dashCount{Name: k, Plays: v})
	}
	slices.SortFunc(out, func(a, b dashCount) int {
		if a.Plays != b.Plays {
			return int(b.Plays - a.Plays)
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// dashboardAPI：GET /api/dashboard。
func (a *Admin) dashboardAPI(w http.ResponseWriter, r *http.Request) {
	m := a.m
	viewer := roleOf(r) == "viewer"
	data := a.mergedDaily(dashboardDays) // 内部自己加锁，先于 m.mu 调用
	var snap *statsSnapshot
	if m.isMaster() {
		snap = a.cluster.statsSnapshot()
	}
	now := time.Now()
	today := dayOf(now)
	v := dashboardView{Role: "admin", Now: now.Unix(), Days: make([]string, dashboardDays), Plays: make([]int64, dashboardDays),
		Bytes: make([]int64, dashboardDays), Heat: make([][24]int64, dashboardDays), Realtime: dashRealtime{Series: make([]int64, 60)}}
	if viewer {
		v.Role = "viewer"
	}
	for i := range v.Days {
		v.Days[dashboardDays-1-i] = dayOf(now.AddDate(0, 0, -i))
	}
	countries, players := map[string]int64{}, map[string]int64{}
	online := map[string]bool{}

	m.mu.RLock()
	names := map[string]string{}
	for _, s := range m.cfg.Sites {
		if viewer && !s.Enabled {
			continue
		}
		names[s.ID] = s.Name
		st := m.stats[s.ID]
		if st == nil {
			continue
		}
		for i, b := range st.series() {
			v.Realtime.Series[i] += b
		}
		for _, c := range st.connIPs() {
			online[c.IP] = true
		}
	}
	m.mu.RUnlock()
	v.Realtime.Online = len(online)

	for i, day := range v.Days {
		for id, ds := range data[day] {
			if _, ok := names[id]; !ok {
				continue
			}
			v.Plays[i] += ds.Plays
			v.Bytes[i] += ds.Bytes
			for h := range ds.Hours {
				v.Heat[i][h] += ds.Hours[h]
			}
			v.Week.Plays += ds.Plays
			v.Week.IPs += ds.IPs
			v.Week.Bytes += ds.Bytes
			countries = addCounts(countries, ds.Countries)
			players = addCounts(players, ds.Players)
		}
	}
	for id, ds := range data[today] {
		name, ok := names[id]
		if !ok {
			continue
		}
		v.Today.Plays += ds.Plays
		v.Today.IPs += ds.IPs
		v.Today.Bytes += ds.Bytes
		if ds.Plays > 0 || ds.Bytes > 0 {
			v.SitesToday = append(v.SitesToday, dashSite{Name: name, Plays: ds.Plays, Bytes: ds.Bytes})
		}
	}
	slices.SortFunc(v.SitesToday, func(a, b dashSite) int {
		if a.Plays != b.Plays {
			return int(b.Plays - a.Plays)
		}
		return strings.Compare(a.Name, b.Name)
	})
	if v.SitesToday == nil {
		v.SitesToday = []dashSite{}
	}
	for _, c := range topCounts(countries, 10) {
		v.Countries = append(v.Countries, dashCountry{Code: c.Name, Name: countryName(c.Name), Plays: c.Plays})
	}
	if v.Countries == nil {
		v.Countries = []dashCountry{}
	}
	v.Players = topCounts(players, 10)
	if snap != nil {
		v.Nodes = []dashNode{}
		for _, n := range snap.nodes {
			dn := dashNode{Name: n.Name, Online: n.Online}
			if rep := snap.reports[n.Name]; rep != nil {
				for id, ds := range rep.Daily[today] {
					if _, ok := names[id]; ok {
						dn.PlaysToday += ds.Plays
					}
				}
			}
			v.Nodes = append(v.Nodes, dn)
		}
	}
	writeJSON(w, 200, v)
}
```

> `connIPs()` 返回 `[]ConnIP`，字段名确认一下（`grep -n "type ConnIP" stats.go`），上面按 `IP` 写。
> `snap.nodes` 元素是 `reportInfo{Name, LastReport, Online}`（report.go:184）。

`admin.go` 路由加：

```go
mux.HandleFunc("GET /api/dashboard", a.authView(a.dashboardAPI))
```

- [ ] **Step 4: 跑测试**

Run: `gofmt -l . ; go vet ./... && go test ./... -race -count=2 -run 'Dashboard|Viewer|Daily'`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add dashboard.go dashboard_test.go admin.go
git commit -m "emby-proxy: 大屏聚合接口 /api/dashboard" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 5: 图表函数抽出 `web/charts.js`，热力图增强

**Files:**
- Create: `web/charts.js`
- Modify: `web/index.html`（删 `lineChart` / `heatMap` / `hoursOf` / `barList`，改为 `<script src="/charts.js">`；`renderStats` 传新参数；`.heat` CSS）
- Modify: `admin.go`（`GET /charts.js` 路由）、`main.go`（embed）

**Interfaces:**
- Produces（全局函数，两页共用）：
  - `lineChart(days, vals, label, showX)`：`label` 用于 aria-label 与 tooltip 单位（默认「次播放」）；`showX=false` 不画横轴标签（实时流量图用）。
  - `heatMap(days, rows, totals)`：`days` 日期数组（`YYYY-MM-DD`），`rows` 每天 24 格数组，`totals` 可选 `[{name, v}]` 显示在上方的 chip。返回 HTML 字符串。
  - `barList(rows, fmt)` 不变。
  - `escHtml(s)`：charts.js 自带，不依赖 index.html 的 `esc`。

- [ ] **Step 1: 写 `web/charts.js`**

```js
// 面板和大屏共用的图表：全部手写 SVG / CSS，不依赖任何库。
// 依赖页面里有 .chart / .heat / .bars 的样式（index.html 与 dashboard.html 各自带）。
const escHtml = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));

// 每日折线：days 为 YYYY-MM-DD，vals 对应数值
function lineChart(days, vals, label = '次播放', showX = true) {
  const W = 720, H = 200, pl = 34, pr = 10, pt = 14, pb = 26, max = Math.max(1, ...vals);
  const x = i => pl + (days.length < 2 ? 0 : i * (W - pl - pr) / (days.length - 1)), y = v => pt + (H - pt - pb) * (1 - v / max);
  const pts = vals.map((v, i) => [x(i), y(v)]);
  const d = pts.map((p, i) => (i ? 'L' : 'M') + p[0].toFixed(1) + ' ' + p[1].toFixed(1)).join(' ');
  const step = Math.ceil(days.length / 8);
  return `<svg class="chart" viewBox="0 0 ${W} ${H}" role="img" aria-label="每日${label}"><defs><linearGradient id="gStat" x1="0" y1="0" x2="0" y2="1"><stop offset="0" style="stop-color:var(--teal)"/><stop offset="1" style="stop-color:var(--teal);stop-opacity:0"/></linearGradient></defs>
    ${[0, .5, 1].map(f => `<line class="gd" x1="${pl}" x2="${W - pr}" y1="${y(max * f)}" y2="${y(max * f)}"/><text x="${pl - 6}" y="${y(max * f) + 3}" text-anchor="end">${Math.round(max * f)}</text>`).join('')}
    <path class="ar" d="${d} L${x(vals.length - 1)} ${H - pb} L${pl} ${H - pb} Z"/><path class="ln" d="${d}"/>
    ${pts.map((p, i) => `<circle cx="${p[0]}" cy="${p[1]}" r="3"><title>${days[i]}：${vals[i]} ${label}</title></circle>`).join('')}
    ${showX ? days.map((dd, i) => i % step === 0 || i === days.length - 1 ? `<text x="${x(i)}" y="${H - 8}" text-anchor="${i === days.length - 1 ? 'end' : i === 0 ? 'start' : 'middle'}">${dd.slice(5)}</text>` : '').join('') : ''}</svg>`;
}

const HEAT_WEEK = ['日', '一', '二', '三', '四', '五', '六'];
// 日期 × 24 小时热力图。days: YYYY-MM-DD 数组；rows: 每天 24 个数；totals: 可选 [{name, v}]，显示在上方
function heatMap(days, rows, totals) {
  const max = Math.max(1, ...rows.flat());
  const dow = d => HEAT_WEEK[new Date(d + 'T12:00:00').getDay()];
  const chips = totals && totals.length ? `<div class="chips" style="margin-bottom:10px">${totals.map(t => `<span class="chip">${escHtml(t.name)} ${t.v}</span>`).join('')}</div>` : '';
  return `${chips}<div class="heat"><span></span>${[...Array(24)].map((_, h) => `<span style="text-align:center">${h % 3 ? '' : h}</span>`).join('')}
    ${days.map((x, i) => `<span>${x.slice(5)} ${dow(x)}</span>` + rows[i].map((v, h) => `<i class="${v ? '' : 'z'}" style="${v ? `opacity:${(.18 + .82 * v / max).toFixed(2)}` : ''}" title="${x} ${dow(x)} ${h}:00 开始播放 ${v} 次"></i>`).join('')).join('')}</div>
    <div class="heatleg"><span>少</span>${[.18, .4, .6, .8, 1].map(o => `<i style="opacity:${o}"></i>`).join('')}<span>多</span></div>`;
}

function barList(rows, fmt) {
  const max = Math.max(1, ...rows.map(r => r.v));
  return rows.length ? `<div class="bars">${rows.map(r => `<div class="b"><span title="${escHtml(r.name)}">${escHtml(r.name)}</span><span><i style="width:${(r.v / max * 100).toFixed(1)}%"></i></span><span>${fmt(r.v)}</span></div>`).join('')}</div>` : '<div class="kv">还没有数据</div>';
}
```

- [ ] **Step 2: 确认全局名不冲突**

charts.js 是普通脚本，顶层 `escHtml` / `HEAT_WEEK` / `lineChart` / `heatMap` / `barList` 会成为 index.html 的全局名；重名会是 SyntaxError 整页白屏。

Run: `grep -n "escHtml\|HEAT_WEEK\|function lineChart\|function heatMap\|function barList" web/index.html`
Expected: 只剩下 Step 3 要删掉的那几处定义（删完后应无输出）。

- [ ] **Step 2b: Go 侧嵌入与路由**

`main.go`：

```go
//go:embed web/index.html
var indexHTML []byte

//go:embed web/charts.js
var chartsJS []byte
```

`admin.go` `Handler()`：

```go
mux.HandleFunc("GET /charts.js", func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(chartsJS)
})
```

- [ ] **Step 3: 改 `web/index.html`**

1. 删除 `lineChart`、`heatMap`、`hoursOf`、`barList` 四个函数（约 1482–1508 行），保留 `let statDays = 7;`。
2. 在 `</head>` 前加 `<script src="/charts.js"></script>`（index.html 的脚本在 body 末尾，charts.js 先加载即可）。
3. `renderStats()` 里的热力图调用改为：

```js
const heatDays = d.days.slice(-7);
const heatRows = heatDays.map(x => { const out = new Array(24).fill(0); Object.values(d.data[x] || {}).forEach(v => (v.hours || []).forEach((n, h) => out[h] += n)); return out; });
const heatTot = d.sites.map(st => ({name: st.name, v: heatDays.reduce((a, x) => a + (((d.data[x] || {})[st.id] || {}).plays || 0), 0)})).filter(r => r.v).sort((a, b) => b.v - a.v);
```
模板里 `${heatMap(d)}` → `${heatMap(heatDays, heatRows, heatTot)}`。
4. CSS：`.heat{grid-template-columns:44px repeat(24,1fr)}` 改为 `64px`（行标多了星期）；新增
   `.heatleg{display:flex;align-items:center;gap:4px;justify-content:flex-end;margin-top:6px;font-size:12px;color:var(--muted)}.heatleg i{width:14px;height:14px;border-radius:3px;background:var(--teal);display:inline-block}`。
5. 统计页顶部加「打开大屏」：`renderStats()` 首次建 `#statBox` 时，`$('#pacts').innerHTML = '<a class="btn" href="/dashboard" target="_blank" rel="noopener">打开大屏</a>'`。

- [ ] **Step 4: 手工验证**

Run: `go build -o /tmp/ep . && go test ./... && grep -c "function lineChart" web/index.html`
Expected: 编译通过、测试全绿、grep 输出 `0`（index.html 里不再有 lineChart 定义）。

启动一个临时实例看统计页（不碰线上）：`CONFIG=$(mktemp -d)/config.json /tmp/ep &`，浏览器开面板 → 统计，确认折线、热力图（带星期、图例、站点 chip）、条形正常，控制台无报错。看完 `kill %1`。

- [ ] **Step 5: 提交**

```bash
git add web/charts.js web/index.html admin.go main.go
git commit -m "emby-proxy: 图表抽到 charts.js，热力图加星期、图例、站点总计" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 6: 大屏页面 `web/dashboard.html`

**Files:**
- Create: `web/dashboard.html`
- Modify: `main.go`（embed）、`admin.go`（`GET /dashboard`）
- Test: `dashboard_test.go`（追加页面路由测试）

**Interfaces:**
- Consumes: `/api/dashboard`（Task 4）、`/charts.js`（Task 5）。

- [ ] **Step 1: 写失败测试**

`dashboard_test.go` 追加：

```go
func TestDashboardPage(t *testing.T) {
	_, srv, _ := newAdmin(t, &Config{})
	code, out := adminDo(t, srv, nil, "GET", "/dashboard", "")
	if code != 200 || !strings.Contains(out, "<!doctype html>") || !strings.Contains(out, "/charts.js") || !strings.Contains(out, "/api/dashboard") {
		t.Fatalf("dashboard page: %d %.200s", code, out)
	}
	code, out = adminDo(t, srv, nil, "GET", "/charts.js", "")
	if code != 200 || !strings.Contains(out, "function heatMap") {
		t.Fatalf("charts.js: %d", code)
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./... -run TestDashboardPage`
Expected: `/dashboard` 404。

- [ ] **Step 3: 页面**

`web/dashboard.html`（深色固定配色，不跟随系统；复用 index.html 的 `.chart` / `.heat` / `.bars` 样式规则，手抄过来）：

```html
<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<meta name="referrer" content="no-referrer">
<title>Emby 反代 · 数据大屏</title>
<style>
:root{color-scheme:dark;--bg:#000;--card:#161617;--text:#f5f5f7;--muted:#a1a1a6;--line:rgba(255,255,255,.1);--teal:#40cbe0;--primary:#0a84ff;--green:#30d158;--danger:#ff453a;--chip:rgba(255,255,255,.07);
  --font:-apple-system,BlinkMacSystemFont,"SF Pro Text","PingFang SC","Helvetica Neue","Microsoft YaHei",sans-serif;--mono:ui-monospace,"SF Mono",Menlo,Consolas,monospace}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--text);font:15px/1.47 var(--font);-webkit-font-smoothing:antialiased}
.top{display:flex;align-items:center;gap:16px;padding:18px 24px 0}
.top h1{font-size:22px;margin:0;font-weight:600}
.top .sp{flex:1}.top .kv{color:var(--muted);font-size:13px}
.btn{background:var(--chip);color:var(--text);border:0;border-radius:999px;padding:6px 14px;font:inherit;cursor:pointer}
.wrap{padding:16px 24px 24px;display:grid;gap:16px;grid-template-columns:repeat(4,1fr)}
.card{background:var(--card);border-radius:18px;padding:16px 18px;min-width:0}
.card h3{margin:0 0 10px;font-size:14px;color:var(--muted);font-weight:500}
.span2{grid-column:span 2}.span4{grid-column:span 4}
.totals{display:grid;grid-template-columns:repeat(5,1fr);gap:16px}
.tot b{display:block;font-size:34px;font-weight:600;letter-spacing:-.02em;font-variant-numeric:tabular-nums}
.tot .cap{color:var(--muted);font-size:13px}
.chart{width:100%;height:auto;display:block}.chart .gd{stroke:var(--line)}.chart text{fill:var(--muted);font-size:11px}
.chart .ar{fill:url(#gStat);opacity:.25}.chart .ln{fill:none;stroke:var(--teal);stroke-width:2}.chart circle{fill:var(--teal)}
.heat{display:grid;grid-template-columns:64px repeat(24,1fr);gap:3px;font-size:11px;color:var(--muted);align-items:center}
.heat i{aspect-ratio:1;background:var(--teal);border-radius:3px;display:block}.heat .z{background:var(--chip)}
.heatleg{display:flex;align-items:center;gap:4px;justify-content:flex-end;margin-top:6px;font-size:12px;color:var(--muted)}
.heatleg i{width:14px;height:14px;border-radius:3px;background:var(--teal);display:inline-block}
.chips{display:flex;flex-wrap:wrap;gap:6px}.chip{background:var(--chip);border-radius:999px;padding:2px 10px;font-size:12px}
.bars .b{display:grid;grid-template-columns:110px 1fr 70px;gap:10px;align-items:center;margin:6px 0;font-size:13px}
.bars .b span:first-child{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.bars .b span:nth-child(2){height:8px;background:var(--chip);border-radius:4px;overflow:hidden}
.bars .b i{display:block;height:100%;background:var(--teal);border-radius:4px}
.bars .b span:last-child{text-align:right;font-variant-numeric:tabular-nums}
.kv{color:var(--muted);font-size:13px}
.node{display:flex;align-items:center;gap:8px;padding:6px 0;border-bottom:1px solid var(--line)}
.node:last-child{border:0}.node .dot{width:8px;height:8px;border-radius:50%;background:var(--danger)}.node .dot.on{background:var(--green)}
.err{background:var(--card);border-radius:18px;padding:24px;margin:24px;text-align:center}.err a{color:var(--primary)}
@media (max-width:1199px){.wrap{grid-template-columns:1fr}.span2,.span4{grid-column:span 1}.totals{grid-template-columns:repeat(2,1fr)}}
</style>
</head>
<body>
<div id="app"></div>
<script src="/charts.js"></script>
<script>
const $ = s => document.querySelector(s);
function fmtBytes(n) {
  const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0; n = Number(n) || 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i ? n.toFixed(n >= 100 ? 0 : 1) : n) + ' ' + u[i];
}
const pad = n => String(n).padStart(2, '0');
let timer = null;

async function load() {
  let r;
  try { r = await fetch('/api/dashboard', {cache: 'no-store'}); } catch (e) { return; }
  if (r.status === 401) {
    clearInterval(timer);
    $('#app').innerHTML = '<div class="err">请先 <a href="/">登录面板</a>，再回到这一页。</div>';
    return;
  }
  if (!r.ok) return;
  render(await r.json());
}

function render(d) {
  const t = new Date(d.now * 1000);
  const site5 = d.sites_today.slice(0, 5).map(s => ({name: s.name, v: s.plays}));
  const countries = d.countries.map(c => ({name: c.name, v: c.plays}));
  const players = d.players.map(p => ({name: p.name, v: p.plays}));
  const heatTot = d.sites_today.map(s => ({name: s.name, v: s.plays})).filter(r => r.v);
  const rt = d.realtime.series, rtDays = rt.map((_, i) => String(i));
  $('#app').innerHTML = `
  <div class="top"><h1>Emby 反代 · 数据大屏</h1><div class="sp"></div>
    <span class="kv">更新于 ${pad(t.getHours())}:${pad(t.getMinutes())}:${pad(t.getSeconds())} · 每 10 秒刷新</span>
    <button class="btn" id="fs">全屏</button></div>
  <div class="wrap">
    <div class="card span4"><div class="totals">
      <div class="tot"><b>${d.today.plays}</b><div class="cap">今天开播 · ${d.today.ips} 个 IP</div></div>
      <div class="tot"><b>${d.week.plays}</b><div class="cap">7 天开播</div></div>
      <div class="tot"><b>${fmtBytes(d.today.bytes)}</b><div class="cap">今天流量</div></div>
      <div class="tot"><b>${fmtBytes(d.week.bytes)}</b><div class="cap">7 天流量</div></div>
      <div class="tot"><b>${d.realtime.online}</b><div class="cap">在线 IP（最近 10 分钟）</div></div></div></div>
    <div class="card span2"><h3>7 天每日开播</h3>${lineChart(d.days, d.plays)}</div>
    <div class="card span2"><h3>最近 60 分钟流量</h3>${lineChart(rtDays, rt, 'B', false)}</div>
    <div class="card span4"><h3>什么时候看得多（近 7 天）</h3>${heatMap(d.days, d.heat, heatTot)}</div>
    <div class="card"><h3>今天各站点开播</h3>${barList(site5, v => v + ' 次')}</div>
    <div class="card"><h3>国家分布（7 天）</h3>${barList(countries, v => v + ' 次')}</div>
    <div class="card"><h3>播放器排行（7 天）</h3>${barList(players, v => v + ' 次')}</div>
    <div class="card"><h3>${d.nodes ? '节点' : '7 天各站点流量'}</h3>${d.nodes
      ? (d.nodes.length ? d.nodes.map(n => `<div class="node"><span class="dot ${n.online ? 'on' : ''}"></span><span>${escHtml(n.name)}</span><span class="sp" style="flex:1"></span><span class="kv">今天 ${n.plays_today} 次</span></div>`).join('') : '<div class="kv">还没有从节点上报</div>')
      : barList(d.sites_today.map(s => ({name: s.name, v: s.bytes})).filter(r => r.v), fmtBytes)}</div>
  </div>`;
  $('#fs').onclick = () => document.fullscreenElement ? document.exitFullscreen() : document.documentElement.requestFullscreen();
}

load();
timer = setInterval(() => { if (!document.hidden) load(); }, 10000);
</script>
</body>
</html>
```

> 实时流量那张图复用 `lineChart`，`showX=false` 不画横轴（分钟序号没意义）；y 轴用字节数原值，够看趋势。

`main.go` 加：

```go
//go:embed web/dashboard.html
var dashboardHTML []byte
```

`admin.go` 路由：

```go
mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Write(dashboardHTML)
})
```

- [ ] **Step 4: 跑测试 + 手工看效果**

Run: `go test ./... && go build -o /tmp/ep .`
临时实例（同 Task 5 Step 4）：登录面板 → 统计 →「打开大屏」。确认：未登录直接开 `/dashboard` 显示登录提示且不刷屏请求；登录后五个大数字、两张折线、热力图、四张卡片正常；窗口缩到 1000px 变单列；「全屏」按钮生效。

- [ ] **Step 5: 提交**

```bash
git add web/dashboard.html main.go admin.go dashboard_test.go
git commit -m "emby-proxy: 数据大屏页 /dashboard" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 7: 面板前端：申请弹窗、申请列表、徽标、通过后预填

**Files:**
- Modify: `web/index.html`

**Interfaces:**
- Consumes: `POST/PUT/DELETE /api/site-requests*`（Task 3）、`S.site_requests`（随 `/api/state` 每 3 秒更新）、`openForm(s)`（index.html:987）。

- [ ] **Step 1: 弹窗 HTML**

在 `<div class="mask" id="expMask">…</div>`（约 449 行）后加：

```html
<div class="mask" id="reqMask">
  <form class="modal" id="reqForm" autocomplete="off" style="max-width:520px">
    <div class="grab"></div>
    <h2>申请站点</h2>
    <div class="help" style="margin-bottom:10px">填想加的 Emby 地址，管理员审核后添加。</div>
    <div class="f"><label>名称</label><input type="text" name="name" maxlength="40" placeholder="如：某某服" required></div>
    <div class="f"><label>Emby 地址</label><input type="text" name="upstream" placeholder="https://emby.example.com:443" required></div>
    <div class="f"><label>备用线路（可选）</label><div id="reqBackups"><input type="text" placeholder="再填一条，有值会自动多出一行"></div></div>
    <div class="err" id="reqErr"></div><div class="kv" id="reqHint"></div>
    <div class="acts"><button type="button" class="btn" data-close>取消</button><div class="sp"></div><button type="submit" class="btn pri">提交申请</button></div>
  </form>
</div>
```

- [ ] **Step 2: 弹窗逻辑**

在 `// ---- 统计 ----` 之前加：

```js
// ---- 站点申请 ----
function openReq() {
  const f = $('#reqForm'); f.reset();
  $('#reqErr').textContent = ''; $('#reqHint').textContent = '';
  $('#reqBackups').innerHTML = '<input type="text" placeholder="再填一条，有值会自动多出一行">';
  openMask('#reqMask');
}
$('#reqBackups').addEventListener('input', e => {
  const box = $('#reqBackups'), ins = [...box.querySelectorAll('input')];
  if (ins[ins.length - 1].value.trim() && ins.length < 8) box.insertAdjacentHTML('beforeend', '<input type="text" placeholder="再填一条">');
});
$('#reqForm').onsubmit = async e => {
  e.preventDefault();
  const f = e.target, backups = [...$('#reqBackups').querySelectorAll('input')].map(i => i.value.trim()).filter(Boolean);
  $('#reqErr').textContent = '';
  let r;
  try { r = await api('POST', '/api/site-requests', {name: f.name.value, upstream: f.upstream.value, backups}); }
  catch (err) { $('#reqErr').textContent = err.message; return; }
  closeMask('#reqMask');
  if (r.exists) toast(`该线路已有站点「${r.site}」，不用重复申请`);
  else if (r.replaced) toast(`同线路已有申请「${r.name}」，已换成你这次提交的`);
  else toast('已提交，等管理员审核');
  S = await api('GET', '/api/state'); render();
};
$('#reqMask [data-close]').onclick = () => closeMask('#reqMask');

const statusTxt = {pending: '待审核', approved: '已通过', rejected: '已拒绝'}, statusCls = {pending: 'w', approved: 'g', rejected: ''};
let reqOpen = null; // null = 跟随「有待审核就展开」，true/false = 用户手动开合过
const pendingCount = () => (S.site_requests || []).filter(q => q.status === 'pending').length;
// 同步生成，直接拼进 renderSites 的 html，随 3 秒轮询一起 morph，不闪
function requestsHTML() {
  const list = S.site_requests || [];
  if (!list.length) return '';
  const pending = pendingCount();
  return `<details class="panel" id="reqPanel" style="max-width:none;margin-bottom:16px" ${reqOpen ?? pending > 0 ? 'open' : ''}>
    <summary style="cursor:pointer"><b>站点申请</b> <span class="kv">${pending ? pending + ' 条待审核' : list.length + ' 条'}</span></summary>
    ${list.map(q => `<div class="row" data-req="${esc(q.id)}" style="padding:8px 0;border-top:1px solid var(--line);align-items:flex-start;gap:12px">
      <div style="flex:1;min-width:0"><b>${esc(q.name)}</b> <span class="chip ${statusCls[q.status]}">${statusTxt[q.status]}</span>
        <div class="kv mono" style="word-break:break-all">${esc(q.upstream)}${(q.backups || []).map(b => '<br>' + esc(b)).join('')}</div>
        <div class="kv">${fmtAgo(q.created)}${q.ip ? ' · ' + esc(q.ip) : ''}${q.ua ? ' · ' + esc(q.ua.slice(0, 60)) : ''}${q.reason ? ' · 原因：' + esc(q.reason) : ''}</div></div>
      ${isViewer() || isNode() ? '' : q.status === 'pending'
        ? `<button class="btn sm pri" data-rq="approve">通过</button><button class="btn sm" data-rq="reject">拒绝</button>`
        : `<button class="btn sm dan" data-rq="del">删除</button>`}</div>`).join('')}</details>`;
}
function bindRequests() {
  const p = $('#reqPanel'); if (!p) return;
  p.ontoggle = () => { reqOpen = p.open; };
  p.querySelectorAll('[data-rq]').forEach(b => b.onclick = async () => {
    const id = b.closest('[data-req]').dataset.req, act = b.dataset.rq;
    try {
      if (act === 'del') { if (!confirm('删除这条申请？')) return; await api('DELETE', '/api/site-requests/' + id); }
      else if (act === 'reject') { const reason = prompt('拒绝原因（可留空）', '') ; if (reason === null) return; await api('PUT', '/api/site-requests/' + id, {action: 'reject', reason}); }
      else {
        const r = await api('PUT', '/api/site-requests/' + id, {action: 'approve'});
        openForm(null);
        const f = $('#form'); f.name.value = r.name; f.upstream.value = r.upstream; f.backups.value = (r.backups || []).join('\n');
        toast('已按申请预填，补好端口 / 密钥后保存');
      }
    } catch (e) { toast(e.message); }
    S = await api('GET', '/api/state'); render();
  });
}
```

> `confirm` / `prompt` 面板里已有先例（`prompt('复制下面的 IP', …)`），沿用。
> `openForm(null)` 会 `f.reset()` 并填默认端口，之后再覆盖 name / upstream / backups，所以不需要改 `openForm` 签名。

- [ ] **Step 3: 接到站点页**

`renderSites()`：

1. 工具栏那行改为：

```js
morph($('#pacts'), search + (isNode() ? '' : '<button class="btn" id="btnReq">申请站点</button>') + (isRO() ? '' : '<button class="btn" id="btnExport">导出账号</button><button class="btn pri" id="btnAdd">＋ 添加站点</button>'));
if ($('#btnReq')) $('#btnReq').onclick = openReq;
```

2. 申请列表插在汇总 `.totals` 之后、站点网格之前：在 `renderSites` 拼 `html` 时，`.totals` 块结束后紧接 `${isNode() ? '' : requestsHTML()}`；函数末尾绑定事件处加一行 `bindRequests();`。`morph` 对 `<details>` 的 `open` 属性按 HTML 比对，用户手动开合后由 `reqOpen` 记住，不会被轮询复位。

3. 徽标：`render()` 里设置 tab 高亮之后加

```js
const sb = $('nav button[data-t=sites]'), pc = pendingCount();
if (sb) sb.innerHTML = '站点' + (pc ? `<span class="badge">${pc}</span>` : '');
```
CSS 加：`nav .badge{display:inline-block;min-width:16px;height:16px;line-height:16px;border-radius:8px;background:var(--danger);color:#fff;font-size:11px;padding:0 4px;margin-left:5px;vertical-align:1px}`

4. `startTimer()` 的跳过条件里加 `$('#reqMask').classList.contains('show')`。

- [ ] **Step 4: 手工验证**

临时实例：设只读密码 → 另一浏览器以只读登录 → 站点页有「申请站点」、无「添加站点」→ 提交一条（含一条备用线路）→ 管理员页站点 Tab 出现红点 1、申请面板展开 → 拒绝带原因 → 只读页能看到「已拒绝 · 原因」→ 再提交一条 → 通过 → 弹出添加站点弹窗已预填名称 / 地址 / 备用线路。重复线路提交看到对应 toast。

- [ ] **Step 5: 提交**

```bash
git add web/index.html
git commit -m "emby-proxy: 面板里提交和审核站点申请" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

### Task 8: 文档

**Files:**
- Modify: `README.md`、`docs/配置手册.md`

- [ ] **Step 1: README 功能清单**

顶部列表加两条（放在「只读账号」那条后面）：

```
- **站点申请**：只读账号可以提交想加的 Emby 地址，管理员在站点页审核：通过即预填「添加站点」，拒绝可写原因，提交时推送通知；同一线路不会重复申请
- **数据大屏**：`/dashboard` 独立页面，深色、全屏、每 10 秒刷新：开播 / 流量 / 在线 IP、7 天折线、热力图、各站点、**国家分布**、**播放器排行**、节点状态；管理员和只读账号登录后都能看
```

「每日统计」那条末尾补「，并按国家和播放器统计开播次数」。

- [ ] **Step 2: 配置手册面板 API**

第 4 节面板 API 表加：

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/site-requests` | 提交站点申请 `{name, upstream, backups[]}`（管理员 / 只读账号）；列表在 `GET /api/state` 的 `site_requests` 里（只读账号看不到提交者 IP / UA） |
| PUT | `/api/site-requests/{id}` | `{action:"approve"}` / `{action:"reject", reason}` |
| DELETE | `/api/site-requests/{id}` | 删除申请 |
| GET | `/api/dashboard` | 大屏数据（管理员 / 只读账号） |

第 6 节面板说明加一段「大屏」：地址 `https://面板地址/dashboard`，需先在同一浏览器登录面板；放电视上可点右上角「全屏」。

同时说明：国家数据现在只要有启用的站点就会下载维护（约几 MB，`data/geoip.txt`）。

- [ ] **Step 3: 提交**

```bash
git add README.md docs/配置手册.md
git commit -m "emby-proxy: 文档补站点申请与数据大屏" -m "Co-Authored-By: Claude Fable 5.1 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_01GLrtY6vzR3HoSG5DLPFWfC"
```

---

## 自检记录

- 与 spec 的差异：申请列表不单开 `GET /api/site-requests`，改放进 `/api/state.site_requests`（随 3 秒轮询，面板不闪、不多一次请求），`pending_requests` 数字由前端从列表算；去重用 `lineHosts` + `hostsOverlap` 取代 `sameHost`；提交前先过 `normalizeSite`。
- Spec 1.1–1.5 → Task 3 / Task 7；Spec 2 → Task 1 / Task 2；Spec 3.1–3.3 → Task 4 / 5 / 6；Spec 3.4 → Task 5；Spec 4「不做」无对应任务；Spec 5 文件清单全部覆盖（`request.go` 取代 spec 里的 `sameHost`，用 `lineHosts` + `hostsOverlap`）。
- 类型一致性：`play(site, ip, item, cc, ua)` 在 Task 1 / 4 / 测试一致；`addCounts` 在 Task 1 定义、Task 4 使用；`countryName` Task 2 定义、Task 4 使用；`heatMap(days, rows, totals)` Task 5 定义、Task 5 / 6 使用；`dashboardView` 字段名与测试一致。
- Review Focus 五条分别落在 Task 3（1、2）、Task 1（3）、Task 1 + Task 4（4）、Task 4 + Task 6（5）。
