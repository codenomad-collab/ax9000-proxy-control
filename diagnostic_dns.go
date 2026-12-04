package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"
)

type dnsProbeResult struct {
	Label      string   `json:"label"`
	Server     string   `json:"server"`
	Type       string   `json:"type"`
	Status     string   `json:"status"`
	Answers    []string `json:"answers"`
	FakeIP     bool     `json:"fake_ip"`
	DurationMS int64    `json:"duration_ms"`
	Error      string   `json:"error,omitempty"`
}
type diagnosticDNSTarget struct {
	Label   string `json:"label"`
	Address string `json:"address"`
}

func dnsQuestion(domain string, kind uint16) []byte {
	b := make([]byte, 12)
	_, _ = rand.Read(b[:2])
	binary.BigEndian.PutUint16(b[2:], 0x100)
	binary.BigEndian.PutUint16(b[4:], 1)
	for _, s := range strings.Split(domain, ".") {
		b = append(b, byte(len(s)))
		b = append(b, s...)
	}
	b = append(b, 0, byte(kind>>8), byte(kind), 0, 1)
	return b
}

// Compressed names are bounded in both hops and expanded length.
func dnsName(b []byte, start int) (string, int, error) {
	at, next := start, -1
	parts := []string{}
	length := 0
	for hops := 0; hops < 128; hops++ {
		if at < 0 || at >= len(b) {
			break
		}
		n := int(b[at])
		if n&0xc0 == 0xc0 {
			if at+1 >= len(b) {
				break
			}
			if next < 0 {
				next = at + 2
			}
			at = (n&63)<<8 | int(b[at+1])
			continue
		}
		if n == 0 {
			if next < 0 {
				next = at + 1
			}
			return strings.Join(parts, "."), next, nil
		}
		if n > 63 || at+1+n > len(b) {
			break
		}
		length += n + 1
		if length > 254 {
			break
		}
		parts = append(parts, string(b[at+1:at+1+n]))
		at += 1 + n
	}
	return "", 0, errors.New("DNS 名称编码无效")
}
func parseDNSAnswer(b, q []byte, kind uint16) ([]string, string, bool, error) {
	if len(b) < 12 || len(q) < 12 || binary.BigEndian.Uint16(b) != binary.BigEndian.Uint16(q) || b[2]&0x80 == 0 || b[2]&0x78 != 0 {
		return nil, "invalid", false, errors.New("DNS 响应标识或格式不匹配")
	}
	if b[2]&2 != 0 {
		return nil, "truncated", true, nil
	}
	status := map[byte]string{0: "ok", 2: "servfail", 3: "nxdomain", 5: "refused"}[b[3]&15]
	if status == "" {
		status = "error"
	}
	if binary.BigEndian.Uint16(b[4:]) != 1 {
		return nil, "invalid", false, errors.New("DNS 问题数量不匹配")
	}
	name, at, e := dnsName(b, 12)
	if e != nil {
		return nil, "invalid", false, e
	}
	wanted, _, _ := dnsName(q, 12)
	if at+4 > len(b) || !strings.EqualFold(name, wanted) || binary.BigEndian.Uint16(b[at:]) != kind || binary.BigEndian.Uint16(b[at+2:]) != 1 {
		return nil, "invalid", false, errors.New("DNS 问题内容不匹配")
	}
	at += 4
	answers := []string{}
	records := map[string][]string{}
	aliases := map[string]string{}
	count := int(binary.BigEndian.Uint16(b[6:]))
	if count > 256 {
		return nil, "invalid", false, errors.New("DNS 回答过多")
	}
	for i := 0; i < count; i++ {
		owner, n, e := dnsName(b, at)
		if e != nil || n+10 > len(b) {
			return nil, "invalid", false, errors.New("DNS 回答格式无效")
		}
		typ, cls, size := binary.BigEndian.Uint16(b[n:]), binary.BigEndian.Uint16(b[n+2:]), int(binary.BigEndian.Uint16(b[n+8:]))
		at = n + 10
		if at+size > len(b) {
			return nil, "invalid", false, io.ErrUnexpectedEOF
		}
		if cls == 1 && typ == kind && ((kind == 1 && size == 4) || (kind == 28 && size == 16)) {
			records[strings.ToLower(owner)] = append(records[strings.ToLower(owner)], net.IP(b[at:at+size]).String())
		}
		if cls == 1 && typ == 5 {
			alias, end, e := dnsName(b, at)
			if e != nil || end > at+size {
				return nil, "invalid", false, errors.New("DNS CNAME编码无效")
			}
			aliases[strings.ToLower(owner)] = strings.ToLower(alias)
		}
		at += size
	}
	if status != "ok" {
		return []string{}, status, false, nil
	}
	current := strings.ToLower(wanted)
	seen := map[string]bool{}
	for hops := 0; hops < 16; hops++ {
		if seen[current] {
			return nil, "invalid", false, errors.New("DNS CNAME循环")
		}
		seen[current] = true
		answers = append(answers, records[current]...)
		next := aliases[current]
		if next == "" {
			break
		}
		current = next
	}
	if status == "ok" && len(answers) == 0 {
		status = "empty"
	}
	return uniqueNames(answers), status, false, nil
}
func dnsExchange(ctx context.Context, server string, q []byte, tcp bool) ([]byte, error) {
	network := "udp"
	if tcp {
		network = "tcp"
	}
	c, e := (&net.Dialer{}).DialContext(ctx, network, server)
	if e != nil {
		return nil, e
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(deadline)
	}
	if tcp {
		frame := append([]byte{byte(len(q) >> 8), byte(len(q))}, q...)
		if _, e = c.Write(frame); e != nil {
			return nil, e
		}
		head := make([]byte, 2)
		if _, e = io.ReadFull(c, head); e != nil {
			return nil, e
		}
		size := int(binary.BigEndian.Uint16(head))
		if size < 12 {
			return nil, io.ErrUnexpectedEOF
		}
		b := make([]byte, size)
		_, e = io.ReadFull(c, b)
		return b, e
	}
	if _, e = c.Write(q); e != nil {
		return nil, e
	}
	b := make([]byte, 4096)
	n, e := c.Read(b)
	return b[:n], e
}
func probeDNS(ctx context.Context, target diagnosticDNSTarget, domain string, kind uint16, ranges []netip.Prefix) dnsProbeResult {
	start := time.Now()
	name := "A"
	if kind == 28 {
		name = "AAAA"
	}
	r := dnsProbeResult{Label: target.Label, Server: target.Address, Type: name, Answers: []string{}, Status: "error"}
	q := dnsQuestion(domain, kind)
	b, e := dnsExchange(ctx, target.Address, q, false)
	if e == nil {
		var truncated bool
		r.Answers, r.Status, truncated, e = parseDNSAnswer(b, q, kind)
		if truncated {
			b, e = dnsExchange(ctx, target.Address, q, true)
			if e == nil {
				r.Answers, r.Status, _, e = parseDNSAnswer(b, q, kind)
			}
		}
	}
	if e != nil {
		r.Status = "error"
		r.Error = "DNS 查询失败或超时"
	}
	for _, s := range r.Answers {
		if ip, e := netip.ParseAddr(s); e == nil {
			for _, prefix := range ranges {
				r.FakeIP = r.FakeIP || prefix.Contains(ip)
			}
		}
	}
	r.DurationMS = time.Since(start).Milliseconds()
	return r
}
