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
// 列表随 /api/state 的 site_requests 返回（只读账号看不到提交者 IP / UA）。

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

// pruneRequestsLocked 清掉过期的已处理申请。调用方需持有 m.mu 写锁。
func (m *Manager) pruneRequestsLocked() {
	if n := pruneRequests(m.cfg.SiteRequests, time.Now()); len(n) != len(m.cfg.SiteRequests) {
		m.cfg.SiteRequests = n
	}
}

// requestList 返回申请列表（新的在前），给 /api/state 用。调用方需持有 m.mu（读锁即可）。
// viewer 去掉提交者 IP / UA，已通过的还去掉线路（它已经是某个站点的上游）。
func (m *Manager) requestList(viewer bool) []SiteRequest {
	out := make([]SiteRequest, 0, len(m.cfg.SiteRequests))
	for i := len(m.cfg.SiteRequests) - 1; i >= 0; i-- { // 后追加的在前，同一秒提交的也按先后排
		c := *m.cfg.SiteRequests[i]
		if viewer {
			c.IP, c.UA = "", ""
			if c.Status == "approved" { // 通过的就是线上站点的上游，只读账号看不到上游
				c.Upstream, c.Backups = "", nil
			}
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(x, y SiteRequest) int { return int(y.Created - x.Created) })
	return out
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
			q.Name, q.Upstream, q.Backups, q.IP, q.UA, q.Created = tmp.Name, tmp.Upstream, tmp.Backups, clientIP(r), r.UserAgent(), now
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
	m.cfg.SiteRequests = append(m.cfg.SiteRequests, &SiteRequest{ID: randHex(4), Name: tmp.Name, Upstream: tmp.Upstream, Backups: tmp.Backups,
		Status: "pending", IP: clientIP(r), UA: r.UserAgent(), Created: now})
	m.mu.Unlock()
	m.save()
	m.notify("新站点申请\n" + tmp.Name + "\n" + tmp.Upstream)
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
	m.pruneRequestsLocked()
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
