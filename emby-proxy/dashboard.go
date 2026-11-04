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
	Role       string        `json:"role"`
	Now        int64         `json:"now"`
	Today      dashTotals    `json:"today"`
	Week       dashTotals    `json:"week"`
	Days       []string      `json:"days"`
	Plays      []int64       `json:"plays"`
	Bytes      []int64       `json:"bytes"`
	Heat       [][24]int64   `json:"heat"`
	SitesToday []dashSite    `json:"sites_today"`
	SitesWeek  []dashSite    `json:"sites_week"`
	Countries  []dashCountry `json:"countries"`
	Players    []dashCount   `json:"players"`
	Realtime   dashRealtime  `json:"realtime"`
	Nodes      []dashNode    `json:"nodes"` // 主节点为数组（可能为空），其它为 null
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
	self := m.selfName() // 自己加锁，先于 m.mu 调用
	if m.isMaster() {
		snap = a.cluster.statsSnapshot()
	}
	now := time.Now()
	today := dayOf(now)
	v := dashboardView{Role: "admin", Now: now.Unix(), Days: make([]string, dashboardDays), Plays: make([]int64, dashboardDays),
		Bytes: make([]int64, dashboardDays), Heat: make([][24]int64, dashboardDays), Realtime: dashRealtime{Series: make([]int64, 60)},
		SitesToday: []dashSite{}, SitesWeek: []dashSite{}, Countries: []dashCountry{}}
	if viewer {
		v.Role = "viewer"
	}
	for i := range v.Days {
		v.Days[dashboardDays-1-i] = dayOf(now.AddDate(0, 0, -i))
	}
	countries, players := map[string]int64{}, map[string]int64{}
	online := map[string]bool{}
	week := map[string]*dashSite{}

	m.mu.RLock()
	withSelf := m.cfg.Cluster.AdvertiseAddr != ""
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
		sv := st.view()
		if snap != nil { // 主节点：本机 + 各在线节点，IP 去重
			sv, _ = snap.site(s.ID, self, sv, withSelf)
		}
		for i, b := range sv.Series {
			v.Realtime.Series[i] += b
		}
		for _, c := range sv.IPs {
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
			v.Week.IPs += ds.IPs // 各天各站点直接相加，只是个量级
			v.Week.Bytes += ds.Bytes
			ws := week[id]
			if ws == nil {
				ws = &dashSite{Name: names[id]}
				week[id] = ws
			}
			ws.Plays += ds.Plays
			ws.Bytes += ds.Bytes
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
	for _, ws := range week {
		if ws.Plays > 0 || ws.Bytes > 0 {
			v.SitesWeek = append(v.SitesWeek, *ws)
		}
	}
	byPlays := func(a, b dashSite) int {
		if a.Plays != b.Plays {
			return int(b.Plays - a.Plays)
		}
		return strings.Compare(a.Name, b.Name)
	}
	slices.SortFunc(v.SitesToday, byPlays)
	slices.SortFunc(v.SitesWeek, byPlays)
	for _, c := range topCounts(countries, 10) {
		v.Countries = append(v.Countries, dashCountry{Code: c.Name, Name: countryName(c.Name), Plays: c.Plays})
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
