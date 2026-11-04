package main

import (
	"encoding/json"
	"strconv"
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
	if v.Nodes != nil {
		t.Fatalf("standalone should have null nodes: %+v", v.Nodes)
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

func TestChartsJS(t *testing.T) {
	_, srv, _ := newAdmin(t, &Config{})
	code, out := adminDo(t, srv, nil, "GET", "/charts.js", "")
	if code != 200 || !strings.Contains(out, "function heatMap") || !strings.Contains(out, "function lineChart") || !strings.Contains(out, "function barList") {
		t.Fatalf("charts.js: %d", code)
	}
}

func TestDashboardPage(t *testing.T) {
	_, srv, _ := newAdmin(t, &Config{})
	code, out := adminDo(t, srv, nil, "GET", "/dashboard", "")
	if code != 200 || !strings.Contains(out, "<!doctype html>") || !strings.Contains(out, "/charts.js") || !strings.Contains(out, "/api/dashboard") {
		t.Fatalf("dashboard page: %d %.200s", code, out)
	}
}

// 主节点大屏：实时流量 / 在线 IP 要合并从节点上报；7 天各站点合计；国家 / 播放器合并上报。
func TestDashboardMergesNodes(t *testing.T) {
	master, _, do, id, _ := clusterMaster(t)
	tok := master.cfg.Cluster.Token
	master.daily.play(id, "1.1.1.1", "100", "CN", "SenPlayer/6")
	series := make([]int64, 60)
	series[59] = 500
	rep := map[string]any{"name": "isif", "sites": map[string]StatsView{id: {Series: series, IPs: []ConnIP{{IP: "9.9.9.9", N: 1}, {IP: "8.8.8.8", N: 1}}}},
		"daily": map[string]map[string]DayStat{dayOf(time.Now()): {id: {Plays: 2, Countries: map[string]int64{"JP": 2}, Players: map[string]int64{"Infuse": 2}}}}}
	body, _ := json.Marshal(rep)
	if code, out := do("POST", "/api/cluster/report", string(body), "Authorization", "Bearer "+tok); code != 200 {
		t.Fatal(out)
	}
	_, out := do("GET", "/api/dashboard", "")
	var v dashboardView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Realtime.Series[59] != 500 || v.Realtime.Online != 2 {
		t.Fatalf("realtime should include node report: %+v", v.Realtime)
	}
	if v.Today.Plays != 3 || len(v.SitesWeek) != 1 || v.SitesWeek[0].Plays != 3 {
		t.Fatalf("today=%+v week=%+v", v.Today, v.SitesWeek)
	}
	if len(v.Countries) != 2 || v.Countries[0].Code != "JP" || v.Countries[0].Plays != 2 || v.Players[0].Name != "Infuse" {
		t.Fatalf("merged countries/players: %+v %+v", v.Countries, v.Players)
	}
	if len(v.Nodes) != 1 || v.Nodes[0].Name != "isif" || !v.Nodes[0].Online || v.Nodes[0].PlaysToday != 2 {
		t.Fatalf("nodes: %+v", v.Nodes)
	}
}

// 大屏 v2：正在播放、线路健康、对比、站点颜色、节点详情。
func TestDashboardV2Fields(t *testing.T) {
	cfg := &Config{Sites: []*Site{
		{ID: "s1", Name: "A服", Enabled: true, Upstream: "https://a.example.net", Backups: []string{"https://a2.example.net"}, Mode: "path", Path: "a"},
	}}
	m, srv, admin := newAdmin(t, cfg)
	adminDo(t, srv, admin, "PUT", "/api/viewers", `{"passwords":["view123"]}`, csrfHeader, "1")
	viewer := adminLogin(t, srv.URL, "view123")
	m.mu.Lock()
	m.reload() // 启动站点，才有 stats 和线路
	m.mu.Unlock()
	// 两个 IP 在播，一个只连接
	st := m.stats["s1"]
	st.begin("1.1.1.1")
	st.begin("2.2.2.2")
	st.begin("3.3.3.3")
	st.startPlay("1.1.1.1|100")
	st.reportPlay("2.2.2.2|101", false)
	// 昨天同时段 2 次、今天 1 次；前 7 天 10 次
	now := time.Now()
	m.daily.now = func() time.Time { return now.AddDate(0, 0, -1) }
	m.daily.play("s1", "5.5.5.5", "1", "CN", "SenPlayer/6")
	m.daily.play("s1", "5.5.5.5", "2", "CN", "SenPlayer/6")
	m.daily.now = func() time.Time { return now.AddDate(0, 0, -9) }
	for i := 0; i < 10; i++ {
		m.daily.play("s1", "6.6.6.6", strconv.Itoa(i), "CN", "SenPlayer/6")
	}
	m.daily.now = func() time.Time { return now }
	m.daily.play("s1", "7.7.7.7", "x", "JP", "Infuse/7")

	var v dashboardView
	_, out := adminDo(t, srv, admin, "GET", "/api/dashboard", "")
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Playing.Streams != 2 || len(v.Playing.Sites) != 1 || v.Playing.Sites[0].Streams != 2 || v.Playing.Sites[0].IPs != 2 {
		t.Fatalf("playing: %+v", v.Playing)
	}
	if len(v.Playing.Countries) != 1 || v.Playing.Countries[0].Code != "??" || v.Playing.Countries[0].Plays != 2 {
		t.Fatalf("playing countries: %+v", v.Playing.Countries)
	}
	if len(v.Lines) != 1 || v.Lines[0].ID != "s1" || len(v.Lines[0].Nodes) != 1 || len(v.Lines[0].Nodes[0].Lines) != 2 || v.Lines[0].Nodes[0].Active != "主线路" || strings.Contains(out, "a2.example.net") {
		t.Fatalf("lines: %+v / %s", v.Lines, out)
	}
	if v.Compare.Yesterday != 2 || v.Compare.TodayPct == nil || *v.Compare.TodayPct != -50 {
		t.Fatalf("compare today: %+v", v.Compare)
	}
	if v.Compare.PrevWeek != 10 || v.Compare.WeekPct == nil || *v.Compare.WeekPct != -70 {
		t.Fatalf("compare week: %+v", v.Compare)
	}
	if len(v.Sites) != 1 || v.Sites[0].Color < 0 || v.Sites[0].Color > 7 || v.Sites[0].Color != siteColor("s1") || v.SitesToday[0].Color != v.Sites[0].Color {
		t.Fatalf("sites/color: %+v %+v", v.Sites, v.SitesToday)
	}
	// 只读账号：同样有线路（无 URL）和在播
	_, vout := adminDo(t, srv, viewer, "GET", "/api/dashboard", "")
	json.Unmarshal([]byte(vout), &v)
	if len(v.Lines) != 1 || v.Playing.Streams != 2 || strings.Contains(vout, "example.net") {
		t.Fatalf("viewer v2: %s", vout)
	}
}

func TestDashboardComparePctNil(t *testing.T) {
	_, srv, admin := newAdmin(t, &Config{Sites: []*Site{{ID: "s1", Name: "A", Enabled: true, Upstream: "https://a.example.net", Mode: "path", Path: "a"}}})
	var v dashboardView
	_, out := adminDo(t, srv, admin, "GET", "/api/dashboard", "")
	json.Unmarshal([]byte(out), &v)
	if v.Compare.TodayPct != nil || v.Compare.WeekPct != nil {
		t.Fatalf("no baseline → pct nil: %+v", v.Compare)
	}
}

func TestDashboardNodeDetails(t *testing.T) {
	master, _, do, id, _ := clusterMaster(t)
	master.mu.Lock()
	master.cfg.Cluster.Weights = map[string]float64{"isif": 2}
	master.mu.Unlock()
	tok := master.cfg.Cluster.Token
	rep := map[string]any{"name": "isif", "sites": map[string]StatsView{id: {}}, "traffic": trafficInfo{Month: time.Now().Format("2006-01"), Bytes: 12345}}
	body, _ := json.Marshal(rep)
	if code, out := do("POST", "/api/cluster/report", string(body), "Authorization", "Bearer "+tok); code != 200 {
		t.Fatal(out)
	}
	var v dashboardView
	_, out := do("GET", "/api/dashboard", "")
	json.Unmarshal([]byte(out), &v)
	var n *dashNode
	for i := range v.Nodes {
		if v.Nodes[i].Name == "isif" {
			n = &v.Nodes[i]
		}
	}
	if n == nil || !n.Online || n.MonthBytes != 12345 || n.Weight != 2 || n.LastReport == 0 {
		t.Fatalf("node details: %+v", v.Nodes)
	}
}

// 线路健康要带各从节点各自的选路（从节点随 10 秒上报带上）；只做控制的主节点本机不列。
func TestDashboardLinesFromNodes(t *testing.T) {
	master, _, do, id, _ := clusterMaster(t)
	tok := master.cfg.Cluster.Token
	rep := map[string]any{"name": "isif", "sites": map[string]StatsView{id: {}},
		"lines": map[string][]lineView{id: {{URL: "https://secret.example.net", Name: "主线路", Down: true}, {Name: "备用线路 1", Active: true, Ms: 80}}}}
	body, _ := json.Marshal(rep)
	if code, out := do("POST", "/api/cluster/report", string(body), "Authorization", "Bearer "+tok); code != 200 {
		t.Fatal(out)
	}
	var v dashboardView
	_, out := do("GET", "/api/dashboard", "")
	json.Unmarshal([]byte(out), &v)
	if len(v.Lines) != 1 || len(v.Lines[0].Nodes) != 1 || v.Lines[0].Nodes[0].Node != "isif" || v.Lines[0].Nodes[0].Active != "备用线路 1" || v.Lines[0].Nodes[0].Ms != 80 || len(v.Lines[0].Nodes[0].Lines) != 2 {
		t.Fatalf("lines from nodes: %+v", v.Lines)
	}
	if strings.Contains(out, "secret.example.net") {
		t.Fatal("line URL must not leak to dashboard")
	}
	// 主节点自己也接流量时本机也列出来
	master.mu.Lock()
	master.cfg.Cluster.AdvertiseAddr = "203.0.113.9"
	master.mu.Unlock()
	_, out = do("GET", "/api/dashboard", "")
	json.Unmarshal([]byte(out), &v)
	if len(v.Lines[0].Nodes) != 2 || v.Lines[0].Nodes[0].Node != "fx" {
		t.Fatalf("with self: %+v", v.Lines[0].Nodes)
	}
}

func TestLineReportPayload(t *testing.T) {
	m, _, _ := newAdmin(t, &Config{Sites: []*Site{{ID: "s1", Name: "A", Enabled: true, Upstream: "https://a.example.net", Backups: []string{"https://b.example.net"}, Mode: "path", Path: "a"}}})
	m.mu.Lock()
	m.reload()
	m.mu.Unlock()
	lr := m.lineReport()
	if len(lr["s1"]) != 2 || lr["s1"][0].URL != "" || lr["s1"][0].Name != "主线路" {
		t.Fatalf("lineReport: %+v", lr)
	}
}
