package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestReviewSplitPlatformRefusal(t *testing.T) {
	release, err := openSplitTunnel(context.Background(), 1080, nil)
	if err == nil || release != nil {
		t.Fatal("split capture must refuse when the platform cannot guarantee loop-free exits")
	}
	if !strings.Contains(err.Error(), "capability_missing") {
		t.Fatalf("want capability_missing, got %v", err)
	}
}

func TestReviewUnknownCaptureRejected(t *testing.T) {
	_, err := startExternal(context.Background(), t.TempDir(), "", "missing", 1, false, true, nil, "bogus", func(string, time.Duration) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "unknown capture mode") {
		t.Fatalf("want unknown capture mode error, got %v", err)
	}
}
