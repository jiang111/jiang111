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
