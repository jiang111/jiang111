package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDailyStats(t *testing.T) {
	d := newDailyStore()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.Local)
	d.now = func() time.Time { return now }
	d.play("s1", "1.1.1.1", "100", "CN", testUA)
	d.play("s1", "1.1.1.1", "100", "CN", testUA) // 30 分钟内同一部不重复计
	d.play("s1", "1.1.1.1", "101", "CN", testUA)
	d.play("s1", "2.2.2.2", "100", "CN", testUA)
	d.visit("s1", "1.1.1.1")
	d.visit("s1", "1.1.1.1")
	d.visit("s1", "2.2.2.2")
	d.bytesTick(map[string]int64{"s1": 1000}) // 第一次只记基准
	d.bytesTick(map[string]int64{"s1": 1500})
	d.bytesTick(map[string]int64{"s1": 200}) // 清零后不倒扣
	d.bytesTick(map[string]int64{"s1": 300})
	now = now.Add(40 * time.Minute)
	d.play("s1", "1.1.1.1", "100", "CN", testUA)
	got := d.export(7)["2026-10-31"]["s1"]
	if got.Plays != 4 || got.IPs != 2 || got.Bytes != 600 {
		t.Fatalf("today: %+v", got)
	}
	now = now.AddDate(0, 0, 1)
	d.play("s1", "3.3.3.3", "1", "CN", testUA)
	ex := d.export(7)
	if ex["2026-11-01"]["s1"].Plays != 1 || ex["2026-10-31"]["s1"].Plays != 4 {
		t.Fatalf("two days: %+v", ex)
	}
	p := t.TempDir() + "/daily.json"
	d.save(p)
	d2 := newDailyStore()
	d2.now = d.now
	d2.load(p)
	if d2.export(7)["2026-10-31"]["s1"].IPs != 2 {
		t.Fatal("reload lost data")
	}
	now = now.AddDate(0, 0, 40)
	d2.bytesTick(nil)
	if len(d2.export(60)) != 0 {
		t.Fatal("old days should be pruned")
	}
}

func TestDailyThroughProxy(t *testing.T) {
	m, entry, _, _ := setup(t, Site{Mode: "path", Path: "hk"})
	get(t, entry.URL+"/hk/emby/Items/1/PlaybackInfo", "X-Real-Ip", "5.5.5.5")
	get(t, entry.URL+"/hk/emby/Items/1/PlaybackInfo", "X-Real-Ip", "5.5.5.5")
	get(t, entry.URL+"/hk/emby/Items/1/PlaybackInfo", "X-Real-Ip", "6.6.6.6")
	today := m.daily.export(1)[dayOf(time.Now())]["s1"]
	if today.Plays != 2 || today.IPs != 2 {
		t.Fatalf("daily via proxy: %+v", today)
	}
	if playItem("/emby/items/abc/playbackinfo") != "abc" || !strings.Contains(dayOf(time.Now()), "-") {
		t.Fatal("playItem")
	}
}

func TestDailyHours(t *testing.T) {
	d := newDailyStore()
	now := time.Date(2026, 10, 31, 21, 5, 0, 0, time.Local)
	d.now = func() time.Time { return now }
	d.play("s1", "1.1.1.1", "1", "CN", testUA)
	d.play("s1", "2.2.2.2", "1", "CN", testUA)
	got := d.export(1)["2026-10-31"]["s1"]
	if got.Hours[21] != 2 || got.Last != now.Unix() {
		t.Fatalf("hours: %+v", got)
	}
}

func TestPlayerName(t *testing.T) {
	cases := map[string]string{
		"SenPlayer/6.2.1 (iPhone; iOS 18.0; Scale/3.00)": "SenPlayer",
		"Infuse-Direct/7.8":     "Infuse",
		"Forward/1.2 CFNetwork": "Forward",
		"VidHub/1.5.0":          "VidHub",
		"Hills/2.0":             "Hills",
		"Yamby/1.0":             "Yamby",
		"Fileball/2.5":          "Fileball",
		"Rex/0.9":               "Rex",
		"Mozilla/5.0 (Windows NT 10.0) Chrome/120 Safari/537.36": "Emby Web",
		"Emby/3.3.0 (Linux;Android 13) ExoPlayerLib/2.18":        "Emby Android",
		"Emby/2.2.5 (iPhone; iOS 17.0)":                          "Emby iOS",
		"Emby/3.1 (Linux;Android 11; AndroidTV)":                 "Emby TV",
		"Emby/1.0 (Apple TV; tvOS 17)":                           "Emby TV",
		"Jellyfin Mobile/1.0":                                    "Jellyfin",
		"MyWeirdPlayer/9.9 (something)":                          "MyWeirdPlayer",
		"":                                                       "未知",
		strings.Repeat("A", 60):                                  strings.Repeat("A", 24),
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
	d.play("s1", "2.2.2.2", "100", "", "Infuse/7")        // 没有国家数据 → ??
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
