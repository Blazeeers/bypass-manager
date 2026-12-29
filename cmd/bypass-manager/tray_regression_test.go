package main

import (
	"context"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/domain/config"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestTrayMissingNodeFileReload(t *testing.T) {
	dir := t.TempDir()
	stage := func() string {
		_, err := startExternal(context.Background(), dir, "", "a", 1, false, true, nil, "existing_proxy", nil, nil)
		return ExecutorStartStageCode(err)
	}
	if got := stage(); got != daemon.ExecutorStageNodesMissing {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(dir, "nodes.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := stage(); got != daemon.ExecutorStageNodeConfigInvalid {
		t.Fatal(got)
	}
}

func TestTrayStableProxyPort(t *testing.T) {
	spec := externalLaunchSpec{capture: "existing_proxy", routing: &config.Input{}}
	first, err := spec.listenProxy()
	if err != nil {
		t.Fatal(err)
	}
	port := first.Addr().(*net.TCPAddr).Port
	spec.routing.PreferredProxyPort = port
	defer first.Close()
	other, err := spec.listenProxy()
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if other.Addr().(*net.TCPAddr).Port == port {
		t.Fatal("busy port reused")
	}
	first.Close()
	next, err := spec.listenProxy()
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if next.Addr().(*net.TCPAddr).Port != port {
		t.Fatal("lost preferred port")
	}
}
