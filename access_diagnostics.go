package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

type diagnosticConfig struct {
	DNSServers  []diagnosticDNSTarget `json:"dns_servers"`
	DHCPDNS     []string              `json:"dhcp_dns"`
	DHCPIPv6DNS []string              `json:"dhcp_ipv6_dns"`
	DNSMode     string                `json:"dns_mode"`
	FakeRanges  []string              `json:"fake_ranges"`
	MixedPort   int                   `json:"-"`
	ranges      []netip.Prefix
}

func readLimitedFile(path string, max int64) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(b)) > max {
		return nil, errors.New("配置过大")
	}
	return b, e
}
func readDHCPDNS(path string) ([]string, []string) {
	b, e := readLimitedFile(path, 256<<10)
	if e != nil {
		return []string{}, []string{}
	}
	v4, v6 := []string{}, []string{}
	inside := false
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		clean := func(s string) string { return strings.Trim(s, "'\"") }
		if f[0] == "config" {
			inside = clean(f[1]) == "dhcp" && clean(f[2]) == "lan"
			continue
		}
		if !inside {
			continue
		}
		value := strings.Join(f[2:], " ")
		if len(value) > 0 && (value[0] == 39 || value[0] == 34) {
			if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
				value = value[1 : 1+end]
			} else {
				continue
			}
		} else {
			value = strings.Fields(value)[0]
		}
		if f[1] == "dhcp_option" && strings.HasPrefix(value, "6,") {
			for _, ip := range strings.Split(value[2:], ",") {
				if p, e := netip.ParseAddr(strings.TrimSpace(ip)); e == nil && p.Is4() {
					v4 = append(v4, p.String())
				}
			}
		}
		if f[1] == "dns1" || f[1] == "dns2" {
			if ip, e := netip.ParseAddr(value); e == nil {
				if ip.Is4() {
					v4 = append(v4, ip.String())
				} else if ip.Is6() {
					v6 = append(v6, ip.String())
				}
			}
		}
		if f[1] == "dns" {
			for _, ip := range strings.Fields(value) {
				if p, e := netip.ParseAddr(ip); e == nil && p.Is6() {
					v6 = append(v6, p.String())
				}
			}
		}
	}
	return uniqueNames(v4), uniqueNames(v6)
}
func (a *App) accessDiagnosticConfig() diagnosticConfig {
	c := diagnosticConfig{DNSServers: []diagnosticDNSTarget{}, DHCPDNS: []string{}, DHCPIPv6DNS: []string{}, FakeRanges: []string{}, ranges: []netip.Prefix{netip.MustParsePrefix("198.18.0.0/15")}}
	c.DHCPDNS, c.DHCPIPv6DNS = readDHCPDNS(a.cfg.DHCPConfigPath)
	for _, ip := range c.DHCPDNS {
		c.DNSServers = append(c.DNSServers, diagnosticDNSTarget{"DHCP 下发 DNS", net.JoinHostPort(ip, "53")})
		if len(c.DNSServers) >= 2 {
			break
		}
	}
	host, _, _ := net.SplitHostPort(a.cfg.Listen)
	if ip, e := netip.ParseAddr(host); e == nil && ip.Is4() {
		c.DNSServers = append(c.DNSServers, diagnosticDNSTarget{"路由器 DNS", net.JoinHostPort(host, "53")})
	}
	paths := append([]string{}, a.cfg.ShellCrashConfigPaths...)
	if a.routing.configured {
		paths = append([]string{filepath.Join(a.routing.policy.Root, "yamls/config.yaml")}, paths...)
	}
	for _, p := range paths {
		b, e := readLimitedFile(p, 2<<20)
		if e != nil {
			continue
		}
		var x struct {
			MixedPort int `yaml:"mixed-port"`
			Port      int `yaml:"port"`
			DNS       struct {
				Enable bool   `yaml:"enable"`
				Listen string `yaml:"listen"`
				Mode   string `yaml:"enhanced-mode"`
				Range  string `yaml:"fake-ip-range"`
				Range6 string `yaml:"fake-ip-range6"`
			} `yaml:"dns"`
		}
		if yaml.Unmarshal(b, &x) != nil {
			continue
		}
		c.MixedPort = x.MixedPort
		if c.MixedPort == 0 {
			c.MixedPort = x.Port
		}
		c.DNSMode = x.DNS.Mode
		for _, r := range []string{x.DNS.Range, x.DNS.Range6} {
			if prefix, e := netip.ParsePrefix(r); e == nil {
				c.ranges = append(c.ranges, prefix)
				c.FakeRanges = append(c.FakeRanges, r)
			}
		}
		if x.DNS.Enable {
			_, port, e := net.SplitHostPort(x.DNS.Listen)
			if e == nil {
				if n, e := strconv.Atoi(port); e == nil && n > 0 && n < 65536 {
					c.DNSServers = append(c.DNSServers, diagnosticDNSTarget{"Mihomo DNS", net.JoinHostPort("127.0.0.1", port)})
				}
			}
		}
		break
	}
	seen := map[string]bool{}
	targets := []diagnosticDNSTarget{}
	for _, t := range c.DNSServers {
		if !seen[t.Address] {
			targets = append(targets, t)
			seen[t.Address] = true
		}
	}
	c.DNSServers = targets
	return c
}

type accessProbeResult struct {
	Status     string          `json:"status"`
	Stage      string          `json:"stage"`
	Address    string          `json:"address,omitempty"`
	TCPMS      int64           `json:"tcp_ms,omitempty"`
	TLSMS      int64           `json:"tls_ms,omitempty"`
	HTTPStatus int             `json:"http_status,omitempty"`
	Error      string          `json:"error,omitempty"`
	Route      *NetworkSession `json:"route,omitempty"`
}

func (a *App) diagnosticRoute(ctx context.Context, domain, port string) *NetworkSession {
	var cancel context.CancelFunc
	ctx, cancel = context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	var c mihomoConnections
	if a.routing.controller(ctx, "GET", "/connections", nil, &c) != nil {
		return nil
	}
	for _, x := range c.Connections {
		if strings.EqualFold(strings.TrimSuffix(x.Metadata.Host, "."), domain) && string(x.Metadata.SourcePort) == port && net.ParseIP(x.Metadata.SourceIP).IsLoopback() {
			return &NetworkSession{Host: domain, SourceIP: x.Metadata.SourceIP, SourcePort: string(x.Metadata.SourcePort), Rule: x.Rule, RulePayload: x.RulePayload, Chains: x.Chains, DestinationIP: x.Metadata.DestinationIP}
		}
	}
	return nil
}
func (a *App) accessProbe(ctx context.Context, domain, address string, proxy bool) accessProbeResult {
	r := accessProbeResult{Status: "failed", Stage: "tcp", Address: address}
	start := time.Now()
	c, e := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", address)
	r.TCPMS = time.Since(start).Milliseconds()
	if e != nil {
		r.Error = "TCP 连接失败或超时"
		return r
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if d, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(d)
	}
	sourcePort := ""
	if proxy {
		r.Stage = "proxy_connect"
		_, e = fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", domain, domain)
		if e != nil {
			r.Error = "无法连接本机代理"
			return r
		}
		reply, e := http.ReadResponse(bufio.NewReader(io.LimitReader(c, 32<<10)), &http.Request{Method: "CONNECT"})
		if e != nil || reply.StatusCode != 200 {
			r.Error = "本机代理未能建立目标连接"
			return r
		}
		_, sourcePort, _ = net.SplitHostPort(c.LocalAddr().String())
		r.Route = a.diagnosticRoute(ctx, domain, sourcePort)
	}
	r.Stage = "tls"
	start = time.Now()
	tc := tls.Client(c, &tls.Config{ServerName: domain, MinVersion: tls.VersionTLS12})
	if e = tc.HandshakeContext(ctx); e != nil {
		r.Error = "TLS 握手或证书校验失败"
		return r
	}
	r.TLSMS = time.Since(start).Milliseconds()
	if proxy && r.Route == nil {
		r.Route = a.diagnosticRoute(ctx, domain, sourcePort)
	}
	r.Stage = "http"
	_, e = fmt.Fprintf(tc, "HEAD / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\nUser-Agent: router-proxy-control-diagnostic\r\n\r\n", domain)
	if e != nil {
		r.Error = "HTTPS 请求发送失败"
		return r
	}
	res, e := http.ReadResponse(bufio.NewReader(io.LimitReader(tc, 32<<10)), &http.Request{Method: "HEAD"})
	if e != nil {
		r.Error = "HTTPS 响应失败或头部过大"
		return r
	}
	_ = res.Body.Close()
	r.HTTPStatus = res.StatusCode
	r.Status = "ok"
	r.Stage = "complete"
	return r
}
func (a *App) diagnosticExisting(ctx context.Context, domain, client string) []NetworkSession {
	result := []NetworkSession{}
	var c mihomoConnections
	if a.routing.controller(ctx, "GET", "/connections", nil, &c) != nil {
		return result
	}
	for _, x := range c.Connections {
		if client != "" && x.Metadata.SourceIP != client {
			continue
		}
		host := strings.ToLower(strings.TrimSuffix(x.Metadata.Host, "."))
		if host != domain && !strings.HasSuffix(host, "."+domain) {
			continue
		}
		result = append(result, NetworkSession{Host: host, SourceIP: x.Metadata.SourceIP, Rule: x.Rule, RulePayload: x.RulePayload, Chains: x.Chains, DestinationIP: x.Metadata.DestinationIP})
		if len(result) >= 20 {
			break
		}
	}
	return result
}
func (a *App) handleAccessDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		writeJSON(w, 200, a.accessDiagnosticConfig())
		return
	}
	if r.Method != "POST" {
		writeError(w, 405, "只支持 GET/POST")
		return
	}
	var req struct {
		Domain   string `json:"domain"`
		ClientIP string `json:"client_ip"`
	}
	if !strictRequest(w, r, &req, 2048) {
		return
	}
	domain, e := normalizeAccessDomain(req.Domain)
	if e != nil {
		writeError(w, 400, e.Error())
		return
	}
	if req.ClientIP != "" {
		ip, e := netip.ParseAddr(req.ClientIP)
		if e != nil || !ip.Is4() || !ip.IsPrivate() {
			writeError(w, 400, "设备地址只接受局域网 IPv4")
			return
		}
	}
	if !a.diagnosticMu.TryLock() {
		writeError(w, 409, "已有访问诊断在执行，请稍后重试")
		return
	}
	defer a.diagnosticMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 22*time.Second)
	defer cancel()
	cfg := a.accessDiagnosticConfig()
	results := make([]dnsProbeResult, len(cfg.DNSServers)*2)
	var wg sync.WaitGroup
	for i, target := range cfg.DNSServers {
		for j, kind := range []uint16{1, 28} {
			wg.Add(1)
			go func(i, j int, target diagnosticDNSTarget, kind uint16) {
				defer wg.Done()
				c, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				results[i*2+j] = probeDNS(c, target, domain, kind, cfg.ranges)
			}(i, j, target, kind)
		}
	}
	wg.Wait()
	directIP := ""
	for _, v := range results {
		if v.Type != "A" || v.FakeIP {
			continue
		}
		for _, s := range v.Answers {
			ip, e := netip.ParseAddr(s)
			if e == nil && !ip.IsUnspecified() && !ip.IsLoopback() && !ip.IsMulticast() {
				directIP = s
				break
			}
		}
		if directIP != "" {
			break
		}
	}
	direct := accessProbeResult{Status: "skipped", Stage: "dns", Error: "未获得可用于普通出站测试的真实 IPv4 地址"}
	proxy := accessProbeResult{Status: "skipped", Stage: "proxy", Error: "未发现本机 HTTP/mixed 代理端口"}
	wg.Add(2)
	go func() {
		defer wg.Done()
		if directIP != "" {
			c, cancel := context.WithTimeout(ctx, 9*time.Second)
			defer cancel()
			direct = a.accessProbe(c, domain, net.JoinHostPort(directIP, "443"), false)
		}
	}()
	go func() {
		defer wg.Done()
		if cfg.MixedPort > 0 {
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			proxy = a.accessProbe(c, domain, net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.MixedPort)), true)
		}
	}()
	wg.Wait()
	observed := a.diagnosticExisting(ctx, domain, req.ClientIP)
	summary := []string{}
	for _, v := range results {
		if v.FakeIP {
			summary = append(summary, v.Label+" 返回 Fake-IP；这本身不等于故障。若 DHCP DNS 返回该地址，需要继续核对上游或重定向路径。")
			break
		}
	}
	if proxy.Status == "ok" && direct.Status == "failed" {
		summary = append(summary, "显式代理路径可建立 HTTPS，普通出站路径失败；普通出站仍可能被透明代理接管，不能单凭此项证明是否直连。")
	}
	if proxy.HTTPStatus >= 400 {
		summary = append(summary, "代理路径已建立 TLS 并收到 HTTP 响应；4xx/5xx 是站点响应，不能单独判定网络不通。")
	}
	if len(observed) == 0 {
		summary = append(summary, "未观察到匹配的现有连接，不代表设备未走代理；短连接或关联 CDN 可能不在此列表。")
	}
	writeJSON(w, 200, map[string]any{"domain": domain, "client_ip": req.ClientIP, "at": time.Now(), "config": cfg, "dns": results, "direct": direct, "proxy": proxy, "observed_connections": observed, "summary": summary, "limitations": []string{"本机探测不等同手机的 DNS/访问路径；设备地址只用于筛选现有连接。", "iCloud 专用代理或应用加密 DNS 可能绕过 DHCP DNS，需要在客户端核对。未发现显式 IPv6 DNS 配置，也不能据此排除路由器自动下发。", "普通出站未强制绕过路由器透明代理，不能等同运营商直连。HTTPS仅测443端口，发送HEAD请求，不保存正文、不修改网络配置。"}})
}
