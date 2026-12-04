package main

import (
	"strings"
	"time"
)

const routingSampleTTL = 45 * time.Minute

func routingXVideoHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "video.twimg.com" || host == "video-s.twimg.com" || strings.HasSuffix(host, ".video.twimg.com") || strings.HasSuffix(host, ".video-s.twimg.com")
}

func routingXImageHost(host string) bool {
	return strings.EqualFold(strings.TrimSuffix(host, "."), "pbs.twimg.com")
}

func routingVideoHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return strings.HasSuffix(host, ".googlevideo.com") || routingXVideoHost(host)
}

func routingSampleKey(group, node string) string { return group + "/" + node }

func routingMediaReady(p routingGroupPolicy) bool {
	return p.Name == "X-STABLE" && p.ImageProbeURL != "" && p.VideoProbeURL != ""
}

func routingSampleFresh(s routingSample, now time.Time) bool {
	return !s.At.IsZero() && !s.At.After(now.Add(time.Minute)) && now.Sub(s.At) <= routingSampleTTL && s.Mbps > 0 && s.Error == ""
}

// Legacy samples remain available for display and generic tests, but cannot be
// mistaken for X image/video evidence when promoting a candidate.
func (g *routingGuard) groupSampleLocked(group, node string) routingSample {
	if s, ok := g.state.Samples[routingSampleKey(group, node)]; ok {
		return s
	}
	return g.state.Samples[node]
}

func (g *routingGuard) describeSampleLocked(s *routingGroupState, p routingGroupPolicy, now time.Time) {
	v := g.groupSampleLocked(p.Name, s.Current)
	s.Mbps, s.SampledAt = v.Mbps, v.At
	s.SampleKind = v.Kind
	if s.SampleKind == "" {
		s.SampleKind = "generic"
	}
	s.SampleTTL = int64(routingSampleTTL / time.Second)
	s.MediaReady = routingMediaReady(p)
	s.SampleAge, s.ImageMS = 0, 0
	s.SampleError = routingSampleErrorText(v.Error)
	s.SampleState = "missing"
	if v.At.IsZero() {
		return
	}
	s.SampleAge = int64(now.Sub(v.At) / time.Second)
	if s.SampleAge < 0 {
		s.SampleAge = 0
	}
	if len(v.ImageRoundsMS) == 2 {
		s.ImageMS = (v.ImageRoundsMS[0] + v.ImageRoundsMS[1]) / 2
	}
	switch {
	case v.At.After(now.Add(time.Minute)) || now.Sub(v.At) > routingSampleTTL:
		s.SampleState = "stale"
	case v.Error != "" || v.Mbps <= 0:
		s.SampleState = "failed"
	default:
		s.SampleState = "fresh"
	}
}

func routingSampleErrorText(kind string) string {
	switch kind {
	case "network":
		return "媒体连接或传输失败"
	case "resource":
		return "测试素材不可用或访问受限，不能据此认定节点故障"
	case "content":
		return "响应不是有效媒体内容"
	case "sample":
		return "下载样本不足，未参与择优"
	case "unconfigured":
		return "尚未配置公开的 X 图片和视频样本"
	case "":
		return ""
	default:
		return "下载验证未完成"
	}
}

func routingPairedWins(candidate, current routingSample, group string) bool {
	return routingPairedWinsThreshold(candidate, current, group, 30)
}
func routingPairedWinsThreshold(candidate, current routingSample, group string, percent int) bool {
	factor := 1 + float64(percent)/100
	imageFactor := 1 - float64(percent)/100
	if len(candidate.Rounds) != 2 || len(current.Rounds) != 2 {
		return false
	}
	videoWins := candidate.Rounds[0] > current.Rounds[0]*factor && candidate.Rounds[1] > current.Rounds[1]*factor
	if group != "X-STABLE" {
		return videoWins
	}
	if candidate.Kind != "x-media" || current.Kind != "x-media" || len(candidate.ImageRoundsMS) != 2 || len(current.ImageRoundsMS) != 2 {
		return false
	}
	imageStable, imageWins, videoStable := true, true, true
	for i := range 2 {
		imageStable = imageStable && candidate.ImageRoundsMS[i] <= current.ImageRoundsMS[i]*1.3+50
		imageWins = imageWins && candidate.ImageRoundsMS[i] < current.ImageRoundsMS[i]*imageFactor
		videoStable = videoStable && candidate.Rounds[i] >= current.Rounds[i]*.9
	}
	return (videoWins && imageStable) || (imageWins && videoStable)
}

func routingMediaFailure(s routingSample, now time.Time) bool {
	return s.Kind == "x-media" && !s.At.IsZero() && !s.At.After(now.Add(time.Minute)) && now.Sub(s.At) <= routingSampleTTL && s.NetworkFailures >= 2
}

func routingQualityScore(s routingSample, group string) float64 {
	if group == "X-STABLE" && len(s.ImageRoundsMS) == 2 {
		return s.Mbps / (1 + (s.ImageRoundsMS[0]+s.ImageRoundsMS[1])/2000)
	}
	return s.Mbps
}

func (g *routingGuard) applyQualityPreferencesLocked(pools map[string][]string, measured map[string][]routingMeasurement, valid map[string]bool, now time.Time, requestedGroup string) {
	for _, p := range g.policy.Groups {
		s := g.state.Groups[p.Name]
		old := g.groupSampleLocked(p.Name, s.Current)
		s.Mbps, s.SampledAt = old.Mbps, old.At
		if (requestedGroup != "" && p.Name != requestedGroup) || (p.Name != "YOUTUBE-2K" && p.Name != "X-STABLE") {
			continue
		}
		failed := s.Failures >= 2 || (p.Name == "X-STABLE" && routingMediaFailure(old, now))
		if !failed && now.Sub(s.LastSwitch) < time.Duration(g.policy.CooldownSeconds)*time.Second {
			continue
		}
		best, score := s.Current, routingQualityScore(old, p.Name)
		if failed {
			score = 0
		}
		for _, m := range measured[p.Name] {
			v := g.groupSampleLocked(p.Name, m.Name)
			if !m.Good || !valid[m.Name] || !routingSampleFresh(v, now) || len(v.Rounds) != 2 {
				continue
			}
			if p.Name == "X-STABLE" {
				if v.Kind != "x-media" || len(v.ImageRoundsMS) != 2 {
					continue
				}
				if !failed && routingCountry(s.Current) != routingCountry(m.Name) {
					continue
				}
			}
			wins := routingSampleFresh(old, now) && routingPairedWinsThreshold(v, old, p.Name, routingImprovement(g.policy))
			candidateScore := routingQualityScore(v, p.Name)
			if (wins || failed) && candidateScore > score {
				best, score = m.Name, candidateScore
			}
		}
		if best != "" && best != s.Current {
			pools[p.Name] = uniqueNames(append([]string{best}, pools[p.Name]...))
			if len(pools[p.Name]) > 3 {
				pools[p.Name] = pools[p.Name][:3]
			}
			s.Reason = "两轮下载达到设定的改善阈值"
			if p.Name == "X-STABLE" {
				s.Reason = "两轮 X 图片与视频验证确认改善，另一项未明显退化"
			}
			if failed {
				s.Reason = "当前线路连续异常，选择同业务已验证候选"
			}
		}
		clean := []string{}
		for _, n := range pools[p.Name] {
			if valid[n] {
				clean = append(clean, n)
			}
		}
		if len(clean) > 0 {
			pools[p.Name] = clean
		}
	}
}
