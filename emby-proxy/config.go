package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Site 是一个反代站点：把一台上游 Emby 服务器通过 端口 / 路径 / 域名 暴露给客户端。
type Site struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Enabled  bool     `json:"enabled"`
	Upstream string   `json:"upstream"`          // 上游地址，如 https://emby.example.com 或 http://1.2.3.4:8096
	Backups  []string `json:"backups,omitempty"` // 备用线路：同一台 Emby 的其它入口，自动测速选路、故障切换（见 lines.go）

	Mode string `json:"mode"`           // port | path | host
	Port int    `json:"port,omitempty"` // mode=port：独立监听端口
	Path string `json:"path,omitempty"` // mode=path：入口端口下的路径前缀（不带斜杠）
	Host string `json:"host,omitempty"` // mode=host：绑定的域名

	PublicURL string `json:"public_url,omitempty"` // 可选：客户端实际访问地址，留空自动识别

	StreamMode  string   `json:"stream_mode"`            // proxy：推流也走本机；direct：推流 302 让客户端直连
	StreamHosts []string `json:"stream_hosts,omitempty"` // 推流分离域名（自动学习 + 手动添加）

	ForwardIP     bool              `json:"forward_ip"`               // 把客户端真实 IP 传给上游
	InsecureTLS   bool              `json:"insecure_tls"`             // 不校验上游证书
	IgnoreExpired bool              `json:"ignore_expired,omitempty"` // 上游证书过期仍连接（仍校验域名和签发链）
	UserAgent     string            `json:"user_agent,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"` // 值支持 {public_base} {public_origin} {client_ip}
	Routes        []Route           `json:"routes,omitempty"`
	ExcludeNodes  []string          `json:"exclude_nodes,omitempty"`  // 不分配到这些节点（如上游封了它的 IP），其用户改由其它节点访问本站
	AccessKey     string            `json:"access_key,omitempty"`     // 访问密钥：客户端地址后面要加 /密钥，否则 404（挡扫描器）
	Icon          string            `json:"icon,omitempty"`           // 图标地址（面板和导出页显示）
	IPPref        string            `json:"ip_pref,omitempty"`        // 连上游优先用 v4 / v6，空 = 跟随全局设置
	ForceOrigin   bool              `json:"force_origin,omitempty"`   // 总是带 Origin / Referer（上游防盗链 403 时用）
	EPCredentials bool              `json:"ep_credentials,omitempty"` // 推流域名（与上游不同域名）也带 Emby 登录凭据
	Remark        string            `json:"remark,omitempty"`
}

type Config struct {
	Listen        string        `json:"listen"`       // 路径/域名模式共用的入口
	AdminListen   string        `json:"admin_listen"` // 管理面板
	AdminPassword string        `json:"admin_password"`
	Secret        string        `json:"secret"`
	ClusterSecret string        `json:"cluster_secret"`        // 推流地址签名密钥，多台服务器通过同步共享
	EntryURL      string        `json:"entry_url,omitempty"`   // 入口的公网地址（仅用于面板显示客户端地址）
	PublicHost    string        `json:"public_host,omitempty"` // 端口模式显示用的服务器 IP/域名
	PortBind      string        `json:"port_bind,omitempty"`   // 独立端口站点的监听地址，空=所有网卡，127.0.0.1=仅本机（前面有 nginx 时）
	NginxCert     string        `json:"nginx_cert,omitempty"`  // 生成 nginx 配置用的证书路径
	NginxKey      string        `json:"nginx_key,omitempty"`
	NginxIPv6     bool          `json:"nginx_ipv6,omitempty"` // nginx 同时监听 IPv6
	PanelURL      string        `json:"panel_url,omitempty"`  // 本机面板的 HTTPS 地址（生成 nginx 面板配置；从节点用它连接主节点）
	Cluster       ClusterConfig `json:"cluster"`
	Members       []Member      `json:"members,omitempty"` // 从节点：主节点下发的节点列表
	DNS           *DNSFailover  `json:"dns,omitempty"`     // 故障接管：自动改 DNS（主节点填写，同步给从节点）
	Sites         []*Site       `json:"sites"`
	// 站点账号：站点 ID → 密文（见 account.go）。只在本机，不同步、不导出
	Accounts map[string]string `json:"accounts,omitempty"`
	// 自动保号设置（见 keepalive.go）。只在本机，不同步、不导出
	Keepalive *KeepaliveConfig `json:"keepalive,omitempty"`
	// 一键导出账号的导出密码（见 export.go），空 = 未开启。只在本机，不同步、不导出
	ExportKey string `json:"export_key,omitempty"`
	// 访问控制（见 access.go），同步给从节点
	Access *AccessConfig `json:"access,omitempty"`
	// 连上游优先用 IPv4 / IPv6（auto | v4 | v6），同步给从节点；站点可单独设置
	IPPref string `json:"ip_pref,omitempty"`
	// 只读账号的密码（见 viewer.go）。只在本机，不同步、不导出
	ViewerPasswords []string `json:"viewer_passwords,omitempty"`
	// 通用反代地址（见 universal.go），同步给从节点
	Universal *UniversalConfig `json:"universal,omitempty"`
	// 只读账号提交的站点申请（见 request.go）。只在本机，不同步、不导出
	SiteRequests []*SiteRequest `json:"site_requests,omitempty"`
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randPassword(n int) string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b)
}

// LoadConfig 读取配置，不存在时生成默认配置（随机密码）。
func LoadConfig(path string) (*Config, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		cfg := &Config{
			Listen:        envOr("LISTEN", ":55661"),
			AdminListen:   envOr("ADMIN_LISTEN", ":55660"),
			AdminPassword: envOr("ADMIN_PASSWORD", randPassword(12)),
			Secret:        randHex(32),
			ClusterSecret: randHex(32),
			Sites:         []*Site{},
		}
		return cfg, true, SaveConfig(path, cfg)
	}
	if err != nil {
		return nil, false, err
	}
	cfg := &Config{}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, false, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	changed := false
	if cfg.Listen == "" {
		cfg.Listen, changed = ":55661", true
	}
	if cfg.AdminListen == "" {
		cfg.AdminListen, changed = ":55660", true
	}
	if cfg.AdminPassword == "" {
		cfg.AdminPassword, changed = randPassword(12), true
	}
	if cfg.Secret == "" {
		cfg.Secret, changed = randHex(32), true
	}
	if cfg.ClusterSecret == "" {
		cfg.ClusterSecret, changed = randHex(32), true
	}
	for _, s := range cfg.Sites {
		if s.ID == "" {
			s.ID, changed = randHex(4), true
		}
		normalizeSite(s)
	}
	if changed {
		err = SaveConfig(path, cfg)
	}
	return cfg, false, err
}

func SaveConfig(path string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func listenPort(addr string) int {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return 0
	}
	p, _ := strconv.Atoi(addr[i+1:])
	return p
}

var pathRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
var hostRe = regexp.MustCompile(`^[a-z0-9.-]{1,253}$`)

func normalizeSite(s *Site) {
	s.Name = strings.TrimSpace(s.Name)
	s.Upstream = strings.TrimSpace(s.Upstream)
	s.Upstream = addScheme(s.Upstream)
	var backups []string
	for _, b := range s.Backups {
		if b = addScheme(strings.TrimSpace(b)); b != "" && b != s.Upstream && !slices.Contains(backups, b) {
			backups = append(backups, b)
		}
	}
	s.Backups = backups
	s.Mode = strings.ToLower(strings.TrimSpace(s.Mode))
	if s.Mode == "" {
		s.Mode = "port"
	}
	s.Path = strings.Trim(strings.TrimSpace(s.Path), "/")
	s.Host = strings.ToLower(strings.TrimSpace(s.Host))
	if i := strings.Index(s.Host, "://"); i >= 0 {
		s.Host = s.Host[i+3:]
	}
	s.Host = strings.TrimRight(s.Host, "/")
	if h, _, ok := strings.Cut(s.Host, ":"); ok {
		s.Host = h
	}
	s.PublicURL = strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	s.AccessKey = strings.Trim(strings.TrimSpace(s.AccessKey), "/")
	s.Icon = strings.TrimSpace(s.Icon)
	if s.StreamMode != "direct" {
		s.StreamMode = "proxy"
	}
	hosts := s.StreamHosts[:0]
	seen := map[string]bool{}
	for _, h := range s.StreamHosts {
		h = strings.ToLower(strings.TrimRight(strings.TrimSpace(h), "/"))
		if h != "" && !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	s.StreamHosts = hosts
	var ex []string
	for _, n := range s.ExcludeNodes {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(ex, n) {
			ex = append(ex, n)
		}
	}
	s.ExcludeNodes = ex
	for k, v := range s.Headers {
		if strings.TrimSpace(k) == "" {
			delete(s.Headers, k)
			continue
		}
		s.Headers[k] = strings.TrimSpace(v)
	}
}

// validateSite 校验站点，others 为其他站点（用于检查端口/路径/域名冲突）。
func validateSite(cfg *Config, s *Site) error {
	normalizeSite(s)
	if s.Name == "" {
		return errors.New("请填写名称")
	}
	if _, err := parseUpstream(s.Upstream); err != nil {
		return err
	}
	if s.AccessKey != "" && !accessKeyRe.MatchString(s.AccessKey) {
		return errors.New("访问密钥只能是 4-64 位字母、数字、_ 或 -")
	}
	if s.Icon != "" {
		if u, err := url.Parse(s.Icon); err != nil || (u.Scheme != "http" && u.Scheme != "https") || len(s.Icon) > 500 {
			return errors.New("图标地址应为 http(s):// 开头的图片地址")
		}
	}
	switch s.IPPref {
	case "", "v4", "v6":
	default:
		return errors.New("IP 优先只能是 v4 / v6 或留空")
	}
	if len(s.Backups) > 8 {
		return errors.New("备用线路最多 8 条")
	}
	for _, b := range s.Backups {
		if _, err := parseUpstream(b); err != nil {
			return fmt.Errorf("备用线路 %s：%v", b, err)
		}
	}
	routes, err := validateRoutes(s.Routes)
	if err != nil {
		return err
	}
	s.Routes = routes
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("客户端访问地址格式不正确，应为 http(s)://域名[:端口][/路径]")
		}
	}
	for _, o := range cfg.Sites {
		if o.ID == s.ID {
			continue
		}
		switch {
		case s.Mode == "port" && o.Mode == "port" && o.Port == s.Port:
			return fmt.Errorf("端口 %d 已被站点「%s」使用", s.Port, o.Name)
		case s.Mode == "path" && o.Mode == "path" && strings.EqualFold(o.Path, s.Path):
			return fmt.Errorf("路径 /%s 已被站点「%s」使用", s.Path, o.Name)
		case s.Mode == "host" && o.Mode == "host" && o.Host == s.Host:
			return fmt.Errorf("域名 %s 已被站点「%s」使用", s.Host, o.Name)
		}
	}
	switch s.Mode {
	case "port":
		if s.Port < 1 || s.Port > 65535 {
			return errors.New("端口需在 1-65535 之间")
		}
		if s.Port == listenPort(cfg.Listen) || s.Port == listenPort(cfg.AdminListen) {
			return fmt.Errorf("端口 %d 与入口/面板端口冲突", s.Port)
		}
		s.Path, s.Host = "", ""
	case "path":
		if !pathRe.MatchString(s.Path) || strings.HasPrefix(s.Path, "__") {
			return errors.New("路径只能包含字母、数字、_ . -，且不能以 __ 开头")
		}
		switch strings.ToLower(s.Path) {
		case "emby", "web", "system", "users", "items", "videos", "audio", "sessions", "socket", "embywebsocket":
			return fmt.Errorf("路径 /%s 与 Emby 自身路径冲突，请换一个", s.Path)
		}
		s.Port, s.Host = 0, ""
	case "host":
		if !hostRe.MatchString(s.Host) {
			return errors.New("域名格式不正确")
		}
		s.Port, s.Path = 0, ""
	default:
		return errors.New("未知的接入方式")
	}
	return nil
}

// addScheme 给没写协议的地址补上协议：域名默认 https（现在的服务器基本都套了证书），
// IP 或非 443 端口（如 :8096）默认 http。
func addScheme(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "://") {
		return raw
	}
	hostport := raw
	if i := strings.IndexAny(hostport, "/?#"); i >= 0 {
		hostport = hostport[:i]
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = strings.Trim(hostport, "[]"), ""
	}
	if net.ParseIP(host) != nil || (port != "" && port != "443") {
		return "http://" + raw
	}
	return "https://" + raw
}

// dupUpstream 检查有没有别的站点用了同一个上游（任意一条线路相同），有则返回提示（不阻止保存）。
func dupUpstream(cfg *Config, s *Site) string {
	mine, err := siteLines(*s)
	if err != nil {
		return ""
	}
	keys := map[string]bool{}
	for _, ln := range mine {
		keys[ln.key] = true
	}
	for _, o := range cfg.Sites {
		if o.ID == s.ID {
			continue
		}
		ls, _ := siteLines(*o)
		for _, ln := range ls {
			if keys[ln.key] {
				return "站点「" + o.Name + "」也用了这个上游地址，确认不是重复添加"
			}
		}
	}
	return ""
}
