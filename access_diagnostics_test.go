package main

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dnsTestAnswer(q []byte, ip []byte) []byte {
	b := append([]byte{}, q...)
	b[2] = 0x81
	b[3] = 0x80
	binary.BigEndian.PutUint16(b[6:], 1)
	kind := binary.BigEndian.Uint16(q[len(q)-4:])
	b = append(b, 0xc0, 0x0c, byte(kind>>8), byte(kind), 0, 1, 0, 0, 0, 60, 0, byte(len(ip)))
	return append(b, ip...)
}
func TestDiagnosticDNSParsesAndRejectsMisleadingAnswers(t *testing.T) {
	q := dnsQuestion("example.com", 1)
	b := dnsTestAnswer(q, []byte{198, 18, 1, 2})
	ans, status, tc, e := parseDNSAnswer(b, q, 1)
	if e != nil || tc || status != "ok" || len(ans) != 1 || ans[0] != "198.18.1.2" {
		t.Fatal(ans, status, e)
	}
	wrong := append([]byte{}, b...)
	wrong[0] ^= 1
	if _, _, _, e = parseDNSAnswer(wrong, q, 1); e == nil {
		t.Fatal("wrong DNS transaction accepted")
	}
	wrong = append([]byte{}, b...)
	wrong[3] = 0x83
	ans, status, _, e = parseDNSAnswer(wrong, q, 1)
	if e != nil || status != "nxdomain" || len(ans) != 0 {
		t.Fatal("negative answer used as success")
	}
	// Replace the compressed answer owner with unrelated.com; its A is not ours.
	unrelated := append([]byte{}, q...)
	unrelated[2] = 0x81
	unrelated[3] = 0x80
	binary.BigEndian.PutUint16(unrelated[6:], 1)
	label := dnsQuestion("unrelated.com", 1)[12:]
	unrelated = append(unrelated, label[:len(label)-4]...)
	unrelated = append(unrelated, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4, 1, 2, 3, 4)
	ans, status, _, e = parseDNSAnswer(unrelated, q, 1)
	if e != nil || status != "empty" || len(ans) != 0 {
		t.Fatal("unrelated RR treated as requested address", ans, status, e)
	}
	if _, _, e = dnsName([]byte{0xc0, 0}, 0); e == nil {
		t.Fatal("compression loop not rejected")
	}
}
func TestDiagnosticDNSUDPAndTruncatedTCPFallback(t *testing.T) {
	var tcp net.Listener
	var udp net.PacketConn
	var e error
	for attempt := 0; attempt < 8; attempt++ {
		tcp, e = net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		udp, e = net.ListenPacket("udp", tcp.Addr().String())
		if e == nil {
			break
		}
		_ = tcp.Close()
	}
	if e != nil {
		t.Fatal(e)
	}
	defer tcp.Close()
	defer udp.Close()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, e := udp.ReadFrom(buf)
			if e != nil {
				return
			}
			q := append([]byte{}, buf[:n]...)
			q[2] = 0x83
			q[3] = 0x80
			_, _ = udp.WriteTo(q, addr)
		}
	}()
	go func() {
		for {
			c, e := tcp.Accept()
			if e != nil {
				return
			}
			func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(time.Second))
				h := make([]byte, 2)
				if _, e = io.ReadFull(c, h); e != nil {
					return
				}
				q := make([]byte, int(binary.BigEndian.Uint16(h)))
				if _, e = io.ReadFull(c, q); e != nil {
					return
				}
				b := dnsTestAnswer(q, []byte{198, 18, 1, 2})
				frame := append([]byte{byte(len(b) >> 8), byte(len(b))}, b...)
				_, _ = c.Write(frame)
			}()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := probeDNS(ctx, diagnosticDNSTarget{"fixture", udp.LocalAddr().String()}, "example.com", 1, []netip.Prefix{netip.MustParsePrefix("198.18.0.0/15")})
	if r.Status != "ok" || !r.FakeIP || len(r.Answers) != 1 {
		t.Fatal("TCP fallback or fake classification failed", r)
	}
}
func TestDiagnosticDHCPAndMihomoDiscovery(t *testing.T) {
	dir := t.TempDir()
	dhcp := filepath.Join(dir, "dhcp")
	_ = os.WriteFile(dhcp, []byte("config dhcp 'other'\n list dhcp_option '6,8.8.8.8'\nconfig dhcp lan\n list dhcp_option '6,192.168.100.165'\n list dns 'fe80::1234'\n"), 0600)
	config := filepath.Join(dir, "mihomo.yaml")
	_ = os.WriteFile(config, []byte("mixed-port: 7890\ndns:\n  enable: true\n  listen: ':1053'\n  enhanced-mode: fake-ip\n  fake-ip-range: 198.18.0.1/16\nsecret: private-must-not-appear\n"), 0600)
	cfg := testConfig("password")
	cfg.Listen = "192.168.100.1:9098"
	cfg.DHCPConfigPath = dhcp
	cfg.ShellCrashConfigPaths = []string{config}
	a := newApp(cfg)
	d := a.accessDiagnosticConfig()
	if d.MixedPort != 7890 || d.DNSMode != "fake-ip" || len(d.DNSServers) != 3 || d.DHCPDNS[0] != "192.168.100.165" || len(d.DHCPIPv6DNS) != 1 {
		t.Fatal("DNS topology incorrect", d)
	}
	if d.DNSServers[2].Address != "127.0.0.1:1053" {
		t.Fatal("wildcard listener not mapped to loopback")
	}
}
func TestAccessDomainNormalizationAndCredentialRejection(t *testing.T) {
	d, e := normalizeAccessDomain("https://WWW.Example.COM/path?private=query")
	if e != nil || d != "www.example.com" {
		t.Fatal(d, e)
	}
	for _, s := range []string{"https://user:password@example.com/", "https://example.com:9097/", "example.com\r\nHeader: value", "127.0.0.1", "bad..com", "a.com/anything", "https://[::1]/", "-bad.com"} {
		if _, e = normalizeAccessDomain(s); e == nil {
			t.Fatal("invalid domain accepted", s)
		}
	}
}
func TestDiagnosticTLSVerificationAndNoBodyDownload(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("untrusted test certificate must fail before HTTP")
	}))
	defer server.Close()
	a := newApp(testConfig("password"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r := a.accessProbe(ctx, "example.com", strings.TrimPrefix(server.URL, "https://"), false)
	if r.Status != "failed" || r.Stage != "tls" {
		t.Fatal("TLS trust failure was treated as success", r)
	}
}
func TestNewToolsRequireAuthenticationAndCSRF(t *testing.T) {
	a := newApp(testConfig("password"))
	id, _, _, _ := a.auth.create()
	for _, path := range []string{"/api/policy", "/api/policy/preview", "/api/policy/apply", "/api/access-diagnostics"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Host = a.cfg.Listen
		res := httptest.NewRecorder()
		a.routes().ServeHTTP(res, req)
		if res.Code != 401 {
			t.Fatal("unauthenticated tools exposed", path, res.Code)
		}
		req = httptest.NewRequest("POST", path, strings.NewReader("{}"))
		req.Host = a.cfg.Listen
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: id})
		res = httptest.NewRecorder()
		a.routes().ServeHTTP(res, req)
		if res.Code != 403 {
			t.Fatal("CSRF bypass", path, res.Code)
		}
	}
}

func TestXiaomiDHCPDNS1IsDiscovered(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dhcp")
	_ = os.WriteFile(p, []byte("config 'dhcp' 'lan'\n option dns1 '192.168.100.165' # AdGuard\n option dns2 '192.168.100.166'\nconfig host 'not-a-dns-section'\n option dns1 '8.8.8.8'\n"), 0600)
	a, b := readDHCPDNS(p)
	if len(a) != 2 || a[0] != "192.168.100.165" || len(b) != 0 {
		t.Fatal("Xiaomi DNS1/2 fields were missed", a, b)
	}
}
