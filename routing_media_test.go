package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestXMediaPolicyRequiresPairedReferencesOnXOnly(t *testing.T) {
	p := routingTestPolicy(t.TempDir())
	p.Groups = p.Groups[:1]
	p.Groups[0].Name = "X-STABLE"
	p.Groups[0].ImageProbeURL = "https://pbs.twimg.com/media/test?format=jpg&name=large"
	p.Groups[0].VideoProbeURL = "https://video-s.twimg.com/vid/test.mp4?tag=29"
	check := func(wantOK bool) {
		t.Helper()
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = parseRoutingPolicy(data)
		if (err == nil) != wantOK {
			t.Fatalf("policy acceptance = %v, want %v: %v", err == nil, wantOK, err)
		}
	}
	check(true)
	p.Groups[0].Name = "AUTO"
	check(false)
	p.Groups[0].Name = "X-STABLE"
	p.Groups[0].VideoProbeURL = ""
	check(false)
	p.Groups[0].ImageProbeURL = ""
	check(true) // Existing policies can retain reachability-only X fallback.
}

func TestXMediaHostsAndReferenceURLs(t *testing.T) {
	for _, host := range []string{"video.twimg.com", "video-s.twimg.com", "edge.video.twimg.com", "VIDEO-S.TWIMG.COM."} {
		if !routingXVideoHost(host) || !routingVideoHost(host) {
			t.Fatal("real X video host missing", host)
		}
	}
	if !routingXImageHost("PBS.TWIMG.COM.") {
		t.Fatal("image host missing")
	}
	for _, host := range []string{"video-s.twimg.com.evil.test", "evilvideo.twimg.com", "pbs.twimg.com.evil.test", "example.test"} {
		if routingXVideoHost(host) || routingXImageHost(host) {
			t.Fatal("unrelated host treated as X media", host)
		}
	}
	if !routingMediaURL("https://video-s.twimg.com/amplify_video/123/vid/test.mp4?tag=29", true) || !routingMediaURL("https://pbs.twimg.com/media/test?format=jpg&name=large", false) {
		t.Fatal("public reference rejected")
	}
	for _, url := range []string{"http://video.twimg.com/test.mp4", "https://video.twimg.com:8443/test.mp4", "https://u:p@video.twimg.com/test.mp4", "https://video.twimg.com/test.mp4?token=private", "https://video.twimg.com/test.mp4?expiration=123&hmac=private", "https://video.twimg.com/test.mp4#private", "https://127.0.0.1/test.mp4", "https://video.twimg.com.evil.test/test.mp4"} {
		if routingMediaURL(url, true) {
			t.Fatal("unsafe or signed reference accepted", url)
		}
	}
}

func TestImageAndVideoPayloadsAreBoundedAndValidated(t *testing.T) {
	imageBody := &routingSlowBody{left: 1 << 20}
	imageHeader := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 1, 2, 3, 4, 5, 6, 7}
	imageClient := &http.Client{Transport: routingRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Range") != "bytes=0-131071" {
			t.Error("image limit not requested")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/jpeg"}}, ContentLength: 1 << 20, Body: io.NopCloser(io.MultiReader(bytes.NewReader(imageHeader), imageBody))}, nil
	})}
	if ms, err := measureRoutingImage(context.Background(), imageClient, "https://pbs.twimg.com/media/test"); err != nil || ms <= 0 {
		t.Fatal("valid image rejected", ms, err)
	}
	if imageBody.read+int64(len(imageHeader)) != routingImageProbeBytes {
		t.Fatal("ignored Range caused unbounded image read", imageBody.read)
	}
	videoBody := &routingSlowBody{left: 8 << 20}
	videoHeader := []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}
	videoClient := &http.Client{Transport: routingRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Range") != "bytes=0-2097151" {
			t.Error("video limit not requested")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"video/mp4"}}, ContentLength: 8 << 20, Body: io.NopCloser(io.MultiReader(bytes.NewReader(videoHeader), videoBody))}, nil
	})}
	if speed, err := measureRoutingVideo(context.Background(), videoClient, "https://video-s.twimg.com/test.mp4", 2<<20); err != nil || speed <= 0 {
		t.Fatal("valid MP4 rejected", speed, err)
	}
	if videoBody.read+int64(len(videoHeader)) != 2<<20 {
		t.Fatal("ignored Range caused unbounded video read", videoBody.read)
	}
	group := routingGroupPolicy{Name: "X-STABLE"}
	if routingRoundCost(group, 8<<20) != (8<<20)+routingImageProbeBytes {
		t.Fatal("image bytes missing from budget")
	}
}

func TestMediaErrorsDoNotMasqueradeAsNodeFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		mime   string
		body   string
		kind   string
	}{
		{403, "video/mp4", "denied", "resource"},
		{404, "video/mp4", "missing", "resource"},
		{429, "video/mp4", "rate limited", "resource"},
		{200, "text/html", strings.Repeat("x", 2<<20), "content"},
		{200, "video/mp4", strings.Repeat("<html>", 400000), "content"},
	} {
		client := &http.Client{Transport: routingRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.mime}}, ContentLength: int64(len(tc.body)), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		_, err := measureRoutingVideo(context.Background(), client, "https://video.twimg.com/test.mp4", 2<<20)
		if err == nil || routingFailureKind(err) != tc.kind {
			t.Fatal("media error was misclassified", tc.status, err)
		}
	}
	client := &http.Client{Transport: routingRoundTripper(func(*http.Request) (*http.Response, error) { return nil, errors.New("TLS failure") })}
	if _, err := measureRoutingImage(context.Background(), client, "https://pbs.twimg.com/media/test"); routingFailureKind(err) != "network" {
		t.Fatal("connection failure not classified")
	}
}
