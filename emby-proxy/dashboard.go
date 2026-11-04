package main

import (
	"hash/fnv"
	"net/http"
	"slices"
	"strings"
	"time"
)

// 数据大屏（/dashboard）用的聚合接口：一次返回 7 天的播放 / 流量 / 热力图、今天各站点、国家分布、播放器排行、
// 正在播放、线路健康、与昨天 / 上周的对比、实时流量与节点状态。管理员和只读账号都能看（里面没有 IP 明细，
// 线路只有「主线路 / 备用 1」这样的名字，没有地址）；只读账号看不到停用的站点。

const (
	dashboardDays = 7
	dashColors    = 8 // 站点色环：ID 哈希到 0..7，所有卡片按它上色
)

type dashboardView struct {
	Role       string        `json:"role"`
	Now        int64         `json:"now"`
	Today      dashTotals    `json:"today"`
	Week       dashTotals    `json:"week"`
	Compare    dashCompare   `json:"compare"`
	Days       []string      `json:"days"`
	Plays      []int64       `json:"plays"`
	Bytes      []int64       `json:"bytes"`
	Heat       [][24]int64   `json:"heat"`
	Sites      []dashSiteRef `json:"sites"`
	SitesToday []dashSite    `json:"sites_today"`
	SitesWeek  []dashSite    `json:"sites_week"`
	Countries  []dashCountry `json:"countries"`
	Players    []dashCount   `json:"players"`
	Playing    dashPlaying   `json:"playing"`
	Lines      []dashLines   `json:"lines"`
	Realtime   dashRealtime  `json:"realtime"`
	Nodes      []dashNode    `json:"nodes"` // 主节点为数组（可能为空），其它为 null
}

type dashTotals struct {
	Plays int64 `json:"plays"`
	IPs   int   `json:"ips"`
	Bytes int64 `json:"bytes"`
}

// dashCompare：今天 vs 昨天同时段（到当前小时为止）、近 7 天 vs 前 7 天。没有基线时百分比为 null。
type dashCompare struct {
	Yesterday int64    `json:"yesterday"` // 昨天到同一小时为止的开播
	TodayPct  *float64 `json:"today_pct"`
	PrevWeek  int64    `json:"prev_week"`
	WeekPct   *float64 `json:"week_pct"`
}

type dashSiteRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color int    `json:"color"`
}
type dashSite struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color int    `json:"color"`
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
type dashPlaying struct {
	Streams   int64             `json:"streams"`
	Sites     []dashPlayingSite `json:"sites"`
	Countries []dashCountry     `json:"countries"` // 在播 IP 的国家分布（Plays 字段是 IP 数）
}
type dashPlayingSite struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Color   int    `json:"color"`
	Streams int64  `json:"streams"`
	IPs     int    `json:"ips"`
}

// dashLines：一个站点在各台服务器上的选路。单机 / 接流量的主节点含本机；只做控制的主节点只列从节点（本机的探测结果没有参考价值）。
type dashLines struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Color int             `json:"color"`
	Nodes []dashNodeLines `json:"nodes"`
}
type dashNodeLines struct {
	Node   string     `json:"node"`
	Active string     `json:"active"` // 正在用的线路名
	Ms     int        `json:"ms"`
	Down   bool       `json:"down"`
	Lines  []dashLine `json:"lines"`
}

func toNodeLines(node string, lv []lineView) dashNodeLines {
	nl := dashNodeLines{Node: node}
	for _, l := range lv {
		nl.Lines = append(nl.Lines, dashLine{Name: l.Name, Ms: l.Ms, Down: l.Down, Active: l.Active, Checked: l.Checked})
		if l.Active {
			nl.Active, nl.Ms, nl.Down = l.Name, l.Ms, l.Down
		}
	}
	return nl
}

type dashLine struct {
	Name    string `json:"name"`
	Ms      int    `json:"ms"`
	Down    bool   `json:"down"`
	Active  bool   `json:"active"`
	Checked int64  `json:"checked,omitempty"`
}
type dashRealtime struct {
	Online int     `json:"online"`
	Series []int64 `json:"series"`
}
type dashNode struct {
	Name       string  `json:"name"`
	Online     bool    `json:"online"`
	PlaysToday int64   `json:"plays_today"`
	MonthBytes int64   `json:"month_bytes"`
	Weight     float64 `json:"weight"`
	Down       bool    `json:"down"`
	InDNS      *bool   `json:"in_dns,omitempty"`
	LastReport int64   `json:"last_report"`
}

// siteColor 把站点 ID 稳定地映射到 0..dashColors-1。
func siteColor(id string) int {
	h := fnv.New32a()
	h.Write([]byte(id))
	return int(h.Sum32() % dashColors)
}

func pct(cur, base int64) *float64 {
	if base == 0 {
		return nil
	}
	p := float64(cur-base) / float64(base) * 100
	return &p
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

func toCountries(m map[string]int64, n int) []dashCountry {
	out := []dashCountry{}
	for _, c := range topCounts(m, n) {
		out = append(out, dashCountry{Code: c.Name, Name: countryName(c.Name), Plays: c.Plays})
	}
	return out
}

// dashboardAPI：GET /api/dashboard。
func (a *Admin) dashboardAPI(w http.ResponseWriter, r *http.Request) {
	m := a.m
	viewer := roleOf(r) == "viewer"
	// 这些内部都自己加锁，必须在拿 m.mu 之前算好
	data := a.mergedDaily(2 * dashboardDays)
	self := m.selfName()
	master := m.isMaster()
	var snap *statsSnapshot
	peers := map[string]peerHealth{}
	now := time.Now()
	month := now.Format("2006-01")
	if master {
		snap = a.cluster.statsSnapshot()
		for _, p := range m.failoverView().Peers {
			peers[p.Name] = p
		}
	}
	today, yesterday := dayOf(now), dayOf(now.AddDate(0, 0, -1))
	v := dashboardView{Role: "admin", Now: now.Unix(), Days: make([]string, dashboardDays), Plays: make([]int64, dashboardDays),
		Bytes: make([]int64, dashboardDays), Heat: make([][24]int64, dashboardDays), Realtime: dashRealtime{Series: make([]int64, 60)},
		Sites: []dashSiteRef{}, SitesToday: []dashSite{}, SitesWeek: []dashSite{}, Lines: []dashLines{},
		Playing: dashPlaying{Sites: []dashPlayingSite{}, Countries: []dashCountry{}}}
	if viewer {
		v.Role = "viewer"
	}
	for i := range v.Days {
		v.Days[dashboardDays-1-i] = dayOf(now.AddDate(0, 0, -i))
	}
	prevWeek := map[string]bool{}
	for i := dashboardDays; i < 2*dashboardDays; i++ {
		prevWeek[dayOf(now.AddDate(0, 0, -i))] = true
	}
	countries, players, playingCC := map[string]int64{}, map[string]int64{}, map[string]int64{}
	online := map[string]bool{}
	week := map[string]*dashSite{}

	m.mu.RLock()
	withSelf := m.cfg.Cluster.AdvertiseAddr != ""
	weights := cloneWeights(m.cfg.Cluster.Weights)
	names := map[string]string{}
	for _, s := range m.cfg.Sites {
		if viewer && !s.Enabled {
			continue
		}
		names[s.ID] = s.Name
		color := siteColor(s.ID)
		v.Sites = append(v.Sites, dashSiteRef{ID: s.ID, Name: s.Name, Color: color})
		dl := dashLines{ID: s.ID, Name: s.Name, Color: color, Nodes: []dashNodeLines{}}
		if lv, _ := m.lineViews(s.ID); len(lv) > 0 && (!master || withSelf) {
			dl.Nodes = append(dl.Nodes, toNodeLines(self, lv))
		}
		if snap != nil {
			for _, n := range snap.nodes {
				if rep := snap.reports[n.Name]; rep != nil && len(rep.Lines[s.ID]) > 0 {
					dl.Nodes = append(dl.Nodes, toNodeLines(n.Name, rep.Lines[s.ID]))
				}
			}
		}
		if len(dl.Nodes) > 0 {
			v.Lines = append(v.Lines, dl)
		}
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
		ps := dashPlayingSite{ID: s.ID, Name: s.Name, Color: color, Streams: sv.Streams}
		for _, c := range sv.IPs {
			online[c.IP] = true
			if c.Play {
				ps.IPs++
				cc := m.geoLookupStr(c.IP)
				if cc == "" {
					cc = "??"
				}
				playingCC[cc]++
			}
		}
		if ps.Streams > 0 || ps.IPs > 0 {
			v.Playing.Sites = append(v.Playing.Sites, ps)
			v.Playing.Streams += ps.Streams
		}
	}
	m.mu.RUnlock()
	v.Realtime.Online = len(online)
	slices.SortFunc(v.Playing.Sites, func(a, b dashPlayingSite) int { return int(b.Streams - a.Streams) })
	v.Playing.Countries = toCountries(playingCC, 6)

	hour := now.Hour()
	for day, sites := range data {
		for id, ds := range sites {
			if _, ok := names[id]; !ok {
				continue
			}
			if prevWeek[day] {
				v.Compare.PrevWeek += ds.Plays
			}
			if day == yesterday {
				for h := 0; h <= hour; h++ {
					v.Compare.Yesterday += ds.Hours[h]
				}
			}
		}
	}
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
				ws = &dashSite{ID: id, Name: names[id], Color: siteColor(id)}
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
			v.SitesToday = append(v.SitesToday, dashSite{ID: id, Name: name, Color: siteColor(id), Plays: ds.Plays, Bytes: ds.Bytes})
		}
	}
	v.Compare.TodayPct = pct(v.Today.Plays, v.Compare.Yesterday)
	v.Compare.WeekPct = pct(v.Week.Plays, v.Compare.PrevWeek)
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
	v.Countries = toCountries(countries, 10)
	v.Players = topCounts(players, 10)
	if snap != nil {
		v.Nodes = []dashNode{}
		for _, n := range snap.nodes { // 已按名字排序
			dn := dashNode{Name: n.Name, Online: n.Online, LastReport: n.LastReport, Weight: 1}
			if w := weights[n.Name]; w > 0 {
				dn.Weight = w
			}
			if rep := snap.reports[n.Name]; rep != nil {
				for id, ds := range rep.Daily[today] {
					if _, ok := names[id]; ok {
						dn.PlaysToday += ds.Plays
					}
				}
				if rep.Traffic != nil && rep.Traffic.Month == month {
					dn.MonthBytes = rep.Traffic.Bytes
				}
			}
			if p, ok := peers[n.Name]; ok {
				dn.Down, dn.InDNS = p.Down, p.InDNS
			}
			v.Nodes = append(v.Nodes, dn)
		}
	}
	writeJSON(w, 200, v)
}
