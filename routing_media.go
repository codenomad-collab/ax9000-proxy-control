package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

const routingImageProbeBytes int64 = 128 << 10

type routingProbeFailure struct{ kind string }

func (e routingProbeFailure) Error() string { return routingSampleErrorText(e.kind) }

func routingFailureKind(err error) string {
	var failure routingProbeFailure
	if errors.As(err, &failure) {
		return failure.kind
	}
	return "network"
}

func routingMediaRequest(ctx context.Context, client *http.Client, target string, limit int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return nil, routingProbeFailure{"content"}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache")
	res, err := client.Do(req)
	if err != nil {
		return nil, routingProbeFailure{"network"}
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
		_ = res.Body.Close()
		return nil, routingProbeFailure{"resource"}
	}
	return res, nil
}

func measureRoutingImage(ctx context.Context, client *http.Client, target string) (float64, error) {
	start := time.Now()
	res, err := routingMediaRequest(ctx, client, target, routingImageProbeBytes)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	typeName, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(typeName, "image/") {
		return 0, routingProbeFailure{"content"}
	}
	first := make([]byte, 12)
	if _, err = io.ReadFull(res.Body, first); err != nil {
		return 0, routingProbeFailure{"sample"}
	}
	valid := (typeName == "image/jpeg" && first[0] == 0xff && first[1] == 0xd8 && first[2] == 0xff) ||
		(typeName == "image/png" && string(first[:8]) == "\x89PNG\r\n\x1a\n") ||
		(typeName == "image/webp" && string(first[:4]) == "RIFF" && string(first[8:12]) == "WEBP") ||
		(typeName == "image/gif" && (string(first[:6]) == "GIF87a" || string(first[:6]) == "GIF89a")) ||
		(typeName == "image/avif" && string(first[4:8]) == "ftyp" && string(first[8:12]) == "avif")
	if !valid {
		return 0, routingProbeFailure{"content"}
	}
	n, err := io.Copy(io.Discard, io.LimitReader(res.Body, routingImageProbeBytes-int64(len(first))))
	n += int64(len(first))
	if err != nil {
		return 0, routingProbeFailure{"network"}
	}
	if n < 1024 {
		return 0, routingProbeFailure{"sample"}
	}
	return float64(time.Since(start)) / float64(time.Millisecond), nil
}

func measureRoutingVideo(ctx context.Context, client *http.Client, target string, limit int64) (float64, error) {
	res, err := routingMediaRequest(ctx, client, target, limit)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	typeName, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || (typeName != "video/mp4" && typeName != "application/octet-stream") {
		return 0, routingProbeFailure{"content"}
	}
	if limit < 1<<20 || (res.ContentLength >= 0 && res.ContentLength < 1<<20) {
		return 0, routingProbeFailure{"sample"}
	}
	start := time.Now()
	first := make([]byte, 12)
	if _, err = io.ReadFull(res.Body, first); err != nil {
		return 0, routingProbeFailure{"network"}
	}
	if string(first[4:8]) != "ftyp" {
		return 0, routingProbeFailure{"content"}
	}
	n, err := io.Copy(io.Discard, io.LimitReader(res.Body, limit-int64(len(first))))
	n += int64(len(first))
	elapsed := time.Since(start).Seconds()
	if n < 1<<20 {
		if err != nil {
			return 0, routingProbeFailure{"network"}
		}
		return 0, routingProbeFailure{"sample"}
	}
	if elapsed < .01 {
		return 0, routingProbeFailure{"sample"}
	}
	if err != nil && ctx.Err() == nil {
		return 0, routingProbeFailure{"network"}
	}
	return float64(n) * 8 / elapsed / 1e6, nil
}

func routingRoundCost(p routingGroupPolicy, payload int64) int64 {
	if p.Name == "X-STABLE" {
		return payload + routingImageProbeBytes
	}
	return payload
}
