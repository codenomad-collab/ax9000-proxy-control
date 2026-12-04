package main

import (
	"reflect"
	"testing"
	"time"
)

func TestSampleFreshnessChangesWithoutAnotherCheck(t *testing.T) {
	g := routingTestGuard(t)
	now := time.Now()
	p := g.policy.Groups[0]
	node := p.Nodes[0]
	for _, tc := range []struct {
		at   time.Time
		err  string
		want string
	}{
		{time.Time{}, "", "missing"},
		{now.Add(-44 * time.Minute), "", "fresh"},
		{now.Add(-46 * time.Minute), "", "stale"},
		{now.Add(2 * time.Minute), "", "stale"},
		{now, "resource", "failed"},
	} {
		g.state.Samples[node] = routingSample{Mbps: 100, At: tc.at, Rounds: []float64{100, 100}, Error: tc.err}
		s := routingGroupState{Current: node}
		g.describeSampleLocked(&s, p, now)
		if s.SampleState != tc.want {
			t.Fatal("freshness incorrect", tc.want, s.SampleState)
		}
	}
}

func TestSampleBusinessIsolationAndLegacyDisplay(t *testing.T) {
	g := routingTestGuard(t)
	node := g.policy.Groups[0].Nodes[0]
	g.state.Samples[node] = routingSample{Mbps: 99, At: time.Now().Add(-time.Hour)}
	g.state.Samples[routingSampleKey("YOUTUBE-2K", node)] = routingSample{Mbps: 200, At: time.Now(), Kind: "generic"}
	g.state.Samples[routingSampleKey("X-STABLE", node)] = routingSample{Mbps: 50, At: time.Now(), Kind: "x-media"}
	if g.groupSampleLocked("YOUTUBE-2K", node).Mbps != 200 || g.groupSampleLocked("X-STABLE", node).Mbps != 50 || g.groupSampleLocked("AUTO", node).Mbps != 99 {
		t.Fatal("sample leaked across services or legacy sample lost")
	}
}

func TestXPromotionUsesFreshPairedMediaAndKeepsCountry(t *testing.T) {
	for _, tc := range []struct {
		name, kind, errorCode, candidateCountry string
		age                                     time.Duration
		networkFailures                         int
		want                                    bool
	}{
		{"fresh media", "x-media", "", "美国", 0, 0, true},
		{"generic cannot promote", "generic", "", "美国", 0, 0, false},
		{"expired cannot promote", "x-media", "", "美国", time.Hour, 0, false},
		{"healthy keeps country", "x-media", "", "日本", 0, 0, false},
		{"resource error is not node failure", "x-media", "resource", "美国", 0, 0, false},
		{"two media network failures allow recovery", "x-media", "network", "日本", 0, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := routingTestGuard(t)
			now := time.Now()
			current, next := "美国 current", tc.candidateCountry+" candidate"
			s := g.state.Groups["X-STABLE"]
			s.Current = current
			old := routingSample{Mbps: 20, At: now, Kind: "x-media", Rounds: []float64{20, 20}, ImageRoundsMS: []float64{200, 200}}
			if tc.errorCode != "" {
				old.Mbps, old.Error, old.NetworkFailures = 0, tc.errorCode, tc.networkFailures
			}
			g.state.Samples[routingSampleKey("X-STABLE", current)] = old
			g.state.Samples[routingSampleKey("X-STABLE", next)] = routingSample{Mbps: 50, At: now.Add(-tc.age), Kind: tc.kind, Rounds: []float64{50, 50}, ImageRoundsMS: []float64{100, 100}}
			pools := map[string][]string{"X-STABLE": {current, next}}
			g.applyQualityPreferencesLocked(pools, map[string][]routingMeasurement{"X-STABLE": {{Name: current, Good: true}, {Name: next, Good: true}}}, map[string]bool{current: true, next: true}, now, "X-STABLE")
			if (pools["X-STABLE"][0] == next) != tc.want {
				t.Fatal("incorrect promotion", pools)
			}
		})
	}
}

func TestXPairedImprovementRejectsImageRegressionAndSingleRound(t *testing.T) {
	old := routingSample{Kind: "x-media", Rounds: []float64{40, 40}, ImageRoundsMS: []float64{200, 200}}
	for _, tc := range []struct {
		video, image []float64
		want         bool
	}{
		{[]float64{60, 60}, []float64{200, 200}, true},
		{[]float64{60, 45}, []float64{200, 200}, false},
		{[]float64{60, 60}, []float64{800, 800}, false},
		{[]float64{39, 39}, []float64{100, 100}, true},
		{[]float64{20, 20}, []float64{100, 100}, false},
	} {
		candidate := routingSample{Kind: "x-media", Rounds: tc.video, ImageRoundsMS: tc.image}
		if routingPairedWins(candidate, old, "X-STABLE") != tc.want {
			t.Fatal("paired comparison incorrect", tc)
		}
	}
	if !reflect.DeepEqual(old.Rounds, []float64{40, 40}) {
		t.Fatal("comparison changed samples")
	}
}
