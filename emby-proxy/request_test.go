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

func stateRequests(t *testing.T, srv *httptest.Server, c *http.Cookie) ([]SiteRequest, string) {
	_, out := adminDo(t, srv, c, "GET", "/api/state", "")
	var st struct {
		Reqs []SiteRequest `json:"site_requests"`
	}
	json.Unmarshal([]byte(out), &st)
	return st.Reqs, out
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
	vlist, vout := stateRequests(t, srv, viewer)
	if len(vlist) != 1 || vlist[0].Name != "B服" || vlist[0].IP != "" || vlist[0].UA != "" || strings.Contains(vout, `"ua":`) {
		t.Fatalf("viewer list: %s", vout)
	}
	list, aout := stateRequests(t, srv, admin)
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
	list, aout = stateRequests(t, srv, admin)
	if list[0].Status != "rejected" || list[0].Reason != "线路不通" || list[0].Decided == 0 {
		t.Fatalf("after reject: %s", aout)
	}
	// 再提交一条并通过：返回预填内容；新的排在前面
	adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"C服","upstream":"c.example.net:8096"}`, csrfHeader, "1")
	list, _ = stateRequests(t, srv, admin)
	if len(list) != 2 || list[0].Name != "C服" || list[0].Upstream != "http://c.example.net:8096" {
		t.Fatalf("order / normalize: %+v", list)
	}
	cid := list[0].ID
	code, out = adminDo(t, srv, admin, "PUT", "/api/site-requests/"+cid, `{"action":"approve"}`, csrfHeader, "1")
	if code != 200 || !strings.Contains(out, `"upstream":"http://c.example.net:8096"`) || !strings.Contains(out, `"name":"C服"`) {
		t.Fatalf("approve: %d %s", code, out)
	}
	// 删除
	if code, _ := adminDo(t, srv, admin, "DELETE", "/api/site-requests/"+cid, "", csrfHeader, "1"); code != 200 {
		t.Fatal("delete")
	}
	if code, _ := adminDo(t, srv, admin, "DELETE", "/api/site-requests/"+cid, "", csrfHeader, "1"); code != 404 {
		t.Fatal("delete twice should be 404")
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

// 通过后的申请线路就是线上站点的上游，只读账号看不到。
func TestViewerHidesApprovedUpstream(t *testing.T) {
	_, srv, admin, viewer := requestSetup(t)
	adminDo(t, srv, viewer, "POST", "/api/site-requests", `{"name":"B服","upstream":"https://b.example.net","backups":["https://b2.example.net"]}`, csrfHeader, "1")
	list, _ := stateRequests(t, srv, admin)
	adminDo(t, srv, admin, "PUT", "/api/site-requests/"+list[0].ID, `{"action":"approve"}`, csrfHeader, "1")
	vlist, out := stateRequests(t, srv, viewer)
	if vlist[0].Status != "approved" || vlist[0].Upstream != "" || len(vlist[0].Backups) != 0 || strings.Contains(out, "b.example.net") {
		t.Fatalf("viewer should not see approved upstream: %s", out)
	}
	if alist, _ := stateRequests(t, srv, admin); alist[0].Upstream != "https://b.example.net" {
		t.Fatal("admin should still see upstream")
	}
}
