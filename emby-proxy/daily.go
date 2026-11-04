package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 每日统计：每个站点每天的播放次数、访问 IP 数、流量，保留 30 天（data/daily.json）。
//   - 播放次数按 PlaybackInfo 计（客户端每次开始播放都会请求它），同一 IP 同一部片子 30 分钟内只算一次，
//     拖动、切换音轨、重连不会重复计数。
//   - 访问 IP 数是当天访问过本站的不同客户端 IP（每站每天最多记 5000 个）。
//   - 流量每分钟从累计流量的增量记入当天。
// 多台服务器时各台记自己处理的部分，从节点随统计上报，主节点面板显示各台之和。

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

type dailyStore struct {
	mu        sync.Mutex
	days      map[string]map[string]*dayAcc // 日期 → 站点 → 累计
	lastPlay  map[string]time.Time          // 站点|IP|片子 → 最近一次计数
	lastBytes map[string]int64              // 站点 → 上次记账时的累计流量
	now       func() time.Time
}

func newDailyStore() *dailyStore {
	return &dailyStore{days: map[string]map[string]*dayAcc{}, lastPlay: map[string]time.Time{}, lastBytes: map[string]int64{}}
}

func (d *dailyStore) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func dayOf(t time.Time) string { return t.Format("2006-01-02") }

// acc 调用方需持有 d.mu。
func (d *dailyStore) acc(day, site string) *dayAcc {
	m := d.days[day]
	if m == nil {
		m = map[string]*dayAcc{}
		d.days[day] = m
	}
	a := m[site]
	if a == nil {
		a = &dayAcc{IPs: map[string]bool{}}
		m[site] = a
	}
	if a.IPs == nil {
		a.IPs = map[string]bool{}
	}
	return a
}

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
	name := strings.TrimSpace(ua)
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

// visit 记一个访问 IP。
func (d *dailyStore) visit(site, ip string) {
	day := dayOf(d.clock())
	d.mu.Lock()
	a := d.acc(day, site)
	if len(a.IPs) < dailyMaxIPs {
		a.IPs[ip] = true
	}
	d.mu.Unlock()
}

// bytesTick 把各站点累计流量的增量记入当天（每分钟调用）。
func (d *dailyStore) bytesTick(totals map[string]int64) {
	day := dayOf(d.clock())
	d.mu.Lock()
	defer d.mu.Unlock()
	for site, cur := range totals {
		last, ok := d.lastBytes[site]
		d.lastBytes[site] = cur
		if ok && cur > last {
			d.acc(day, site).Bytes += cur - last
		}
	}
	d.pruneLocked()
}

func (d *dailyStore) pruneLocked() {
	cut := dayOf(d.clock().AddDate(0, 0, -dailyKeep))
	for day := range d.days {
		if day < cut {
			delete(d.days, day)
		}
	}
}

// export 返回最近 n 天（含今天）的统计：日期 → 站点 → 数字。
func (d *dailyStore) export(n int) map[string]map[string]DayStat {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]map[string]DayStat{}
	now := d.clock()
	for i := 0; i < n; i++ {
		day := dayOf(now.AddDate(0, 0, -i))
		for site, a := range d.days[day] {
			if out[day] == nil {
				out[day] = map[string]DayStat{}
			}
			out[day][site] = DayStat{Plays: a.Plays, IPs: len(a.IPs), Bytes: a.Bytes, Hours: a.Hours, Last: a.Last,
				Countries: maps.Clone(a.Countries), Players: maps.Clone(a.Players)}
		}
	}
	return out
}

func (d *dailyStore) dropSite(site string) {
	d.mu.Lock()
	for _, m := range d.days {
		delete(m, site)
	}
	d.mu.Unlock()
}

func (m *Manager) dailyPath() string { return filepath.Join(filepath.Dir(m.path), "daily.json") }

func (d *dailyStore) save(path string) {
	d.mu.Lock()
	data, err := json.Marshal(d.days)
	d.mu.Unlock()
	if err == nil {
		writeFileAtomic(path, data)
	}
}

func (d *dailyStore) load(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var days map[string]map[string]*dayAcc
	if json.Unmarshal(data, &days) != nil {
		return
	}
	d.mu.Lock()
	d.days = days
	d.pruneLocked()
	d.mu.Unlock()
}

// dailyTick 每分钟：记流量增量并保存。
func (m *Manager) dailyTick() {
	m.mu.RLock()
	totals := map[string]int64{}
	for id, st := range m.stats {
		totals[id] = st.Bytes.Load()
	}
	m.mu.RUnlock()
	m.daily.bytesTick(totals)
	m.daily.save(m.dailyPath())
}

// playItem 从 /items/{id}/playbackinfo 里取片子 ID。
func playItem(p string) string {
	i := strings.Index(p, "/items/")
	if i < 0 {
		return ""
	}
	rest := p[i+len("/items/"):]
	id, _, _ := strings.Cut(rest, "/")
	return id
}

// mergedDaily 返回最近 n 天的每日统计；主节点加上各从节点上报的。调用方不能持有 m.mu。
func (a *Admin) mergedDaily(n int) map[string]map[string]DayStat {
	m := a.m
	data := m.daily.export(n)
	if !m.isMaster() {
		return data
	}
	keep := map[string]bool{}
	now := time.Now()
	for i := 0; i < n; i++ {
		keep[dayOf(now.AddDate(0, 0, -i))] = true
	}
	a.cluster.mu.Lock()
	defer a.cluster.mu.Unlock()
	for _, rep := range a.cluster.reports {
		if time.Since(time.Unix(rep.Time, 0)) > 24*time.Hour {
			continue
		}
		for day, sites := range rep.Daily {
			if !keep[day] {
				continue
			}
			for site, v := range sites {
				if data[day] == nil {
					data[day] = map[string]DayStat{}
				}
				cur := data[day][site]
				cur.Plays += v.Plays
				cur.IPs += v.IPs
				cur.Bytes += v.Bytes
				for h := range cur.Hours {
					cur.Hours[h] += v.Hours[h]
				}
				cur.Last = max(cur.Last, v.Last)
				cur.Countries = addCounts(cur.Countries, v.Countries)
				cur.Players = addCounts(cur.Players, v.Players)
				data[day][site] = cur
			}
		}
	}
	return data
}

// ---- 面板 ----

type statsSite struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// statsAPI：GET /api/stats?days=7。主节点合并各节点上报的每日统计。
func (a *Admin) statsAPI(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if n <= 0 || n > dailyKeep {
		n = 7
	}
	m := a.m
	data := a.mergedDaily(n)
	viewer := roleOf(r) == "viewer"
	m.mu.RLock()
	sites := []statsSite{}
	keep := map[string]bool{}
	for _, s := range m.cfg.Sites {
		if viewer && !s.Enabled {
			continue
		}
		sites = append(sites, statsSite{s.ID, s.Name})
		keep[s.ID] = true
	}
	m.mu.RUnlock()
	now := time.Now()
	days := make([]string, n)
	for i := range days {
		days[n-1-i] = dayOf(now.AddDate(0, 0, -i))
	}
	for day, ss := range data {
		for id := range ss {
			if !keep[id] {
				delete(ss, id)
			}
		}
		if len(ss) == 0 {
			delete(data, day)
		}
	}
	sort.Strings(days)
	writeJSON(w, 200, map[string]any{"days": days, "sites": sites, "data": data})
}
