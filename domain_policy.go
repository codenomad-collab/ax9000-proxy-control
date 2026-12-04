package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"go.yaml.in/yaml/v3"
)

type domainPolicyRule struct {
	Domain string `json:"domain"`
	Match  string `json:"match"`
	Target string `json:"target"`
}

var policyTargets = []string{"DIRECT", "AI-US-STABLE", "YOUTUBE-2K", "X-STABLE", "GOOGLE-AUTO", "AUTO"}
var policyRegions = []string{"US", "JP", "SG", "HK", "TW", "KR", "GB", "DE", "FR", "NL", "CA", "AU", "OTHER"}

const domainPolicyMarker = "router-proxy-control:domain-policy"

func normalizeAccessDomain(input string) (string, error) {
	s := strings.TrimSpace(input)
	if len(s) > 2048 || strings.ContainsAny(s, "\r\n\x00") {
		return "", errors.New("域名格式不正确")
	}
	if strings.Contains(s, "://") {
		u, e := url.Parse(s)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (u.Port() != "" && u.Port() != "443" && u.Port() != "80") {
			return "", errors.New("只接受 HTTP/HTTPS 域名，不能包含登录信息或其他端口")
		}
		s = u.Hostname()
	}
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	if len(s) > 253 || net.ParseIP(s) != nil || !strings.Contains(s, ".") {
		return "", errors.New("请输入完整域名，不接受 IP 地址")
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("域名标签格式不正确")
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", errors.New("域名只支持字母、数字和连字符；中文域名请使用 Punycode")
			}
		}
	}
	return s, nil
}
func validateEditableRules(regions []string, rules []domainPolicyRule) error {
	if len(regions) > len(policyRegions) || len(rules) > 100 {
		return errors.New("地区或域名规则数量过多（规则最多100条）")
	}
	seen := map[string]bool{}
	for _, r := range regions {
		if !containsString(policyRegions, r) || seen[r] {
			return errors.New("候选地区无效或重复")
		}
		seen[r] = true
	}
	seen = map[string]bool{}
	for _, r := range rules {
		d, e := normalizeAccessDomain(r.Domain)
		if e != nil || d != r.Domain {
			return errors.New("域名规则需要使用规范化域名")
		}
		if (r.Match != "exact" && r.Match != "suffix") || !containsString(policyTargets, r.Target) {
			return errors.New("域名匹配方式或目标分组不正确")
		}
		k := r.Match + "/" + d
		if seen[k] {
			return fmt.Errorf("域名规则重复：%s", d)
		}
		seen[k] = true
	}
	return nil
}
func domainRuleText(r domainPolicyRule) string {
	kind := "DOMAIN"
	if r.Match == "suffix" {
		kind = "DOMAIN-SUFFIX"
	}
	return kind + "," + r.Domain + "," + r.Target
}

// Ownership is an explicit YAML comment, never guessed from a domain or target.
// AI rules are retained first so broad custom suffix rules cannot divert AI.
func renderDomainPolicies(rules *yaml.Node, custom []domainPolicyRule) error {
	ai, rest := []*yaml.Node{}, []*yaml.Node{}
	for _, n := range rules.Content {
		if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n.LineComment), "#")) == domainPolicyMarker {
			continue
		}
		if strings.HasSuffix(n.Value, ",AI-US-STABLE") {
			ai = append(ai, n)
		} else {
			rest = append(rest, n)
		}
	}
	for _, r := range custom {
		if r.Target == "AI-US-STABLE" {
			continue
		}
		for _, n := range ai {
			parts := strings.Split(n.Value, ",")
			if len(parts) != 3 {
				continue
			}
			inside := parts[0] == "DOMAIN" && r.Domain == parts[1] || parts[0] == "DOMAIN-SUFFIX" && (r.Domain == parts[1] || strings.HasSuffix(r.Domain, "."+parts[1]))
			if inside {
				return fmt.Errorf("%s 属于受保护的 AI 美国规则，不能转到 %s", r.Domain, r.Target)
			}
		}
	}
	result := append([]*yaml.Node{}, ai...)
	for _, r := range custom {
		result = append(result, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: domainRuleText(r), LineComment: domainPolicyMarker})
	}
	rules.Content = append(result, rest...)
	return nil
}
func routingImprovement(p routingPolicy) int {
	if p.ImprovementPercent == 0 {
		return 30
	}
	return p.ImprovementPercent
}
func routingRegion(name string) string {
	runes := []rune(name)
	for i := 0; i+1 < len(runes); i++ {
		if runes[i] >= 0x1f1e6 && runes[i] <= 0x1f1ff && runes[i+1] >= 0x1f1e6 && runes[i+1] <= 0x1f1ff {
			return string([]rune{'A' + runes[i] - 0x1f1e6, 'A' + runes[i+1] - 0x1f1e6})
		}
	}
	for _, v := range [][2]string{{"美国", "US"}, {"日本", "JP"}, {"新加坡", "SG"}, {"香港", "HK"}, {"台湾", "TW"}, {"韩国", "KR"}, {"英国", "GB"}, {"德国", "DE"}, {"加拿大", "CA"}, {"澳大利亚", "AU"}, {"澳洲", "AU"}, {"法国", "FR"}, {"荷兰", "NL"}} {
		if strings.Contains(name, v[0]) {
			return v[1]
		}
	}
	return "OTHER"
}

func routingRegionAllowed(regions []string, name string) bool {
	if len(regions) == 0 {
		return true
	}
	region := routingRegion(name)
	if !containsString(policyRegions, region) {
		region = "OTHER"
	}
	return containsString(regions, region)
}
