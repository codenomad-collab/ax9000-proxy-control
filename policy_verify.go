package main

import (
	"context"
	"errors"
	"go.yaml.in/yaml/v3"
	"reflect"
	"strings"
)

// Check the engine's ordered domain rules, not just successful HTTP reload.
func (g *routingGuard) verifyRenderedDomainRules(ctx context.Context, rendered []byte) error {
	var doc struct {
		Rules []string `yaml:"rules"`
	}
	if e := yaml.Unmarshal(rendered, &doc); e != nil {
		return e
	}
	canonical := func(kind, payload, target string) string {
		kind = strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(kind)), "-", "")
		if kind != "DOMAIN" && kind != "DOMAINSUFFIX" {
			return ""
		}
		return kind + "|" + strings.ToLower(strings.TrimSpace(payload)) + "|" + strings.TrimSpace(target)
	}
	expected := []string{}
	for _, rule := range doc.Rules {
		p := strings.Split(rule, ",")
		if len(p) >= 3 {
			if c := canonical(p[0], p[1], p[2]); c != "" {
				expected = append(expected, c)
			}
		}
	}
	var live struct {
		Rules []struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
			Proxy   string `json:"proxy"`
		} `json:"rules"`
	}
	if e := g.controller(ctx, "GET", "/rules", nil, &live); e != nil {
		return e
	}
	actual := []string{}
	for _, r := range live.Rules {
		if c := canonical(r.Type, r.Payload, r.Proxy); c != "" {
			actual = append(actual, c)
		}
	}
	if !reflect.DeepEqual(expected, actual) {
		return errors.New("热加载后域名规则与预览不一致")
	}
	return nil
}
