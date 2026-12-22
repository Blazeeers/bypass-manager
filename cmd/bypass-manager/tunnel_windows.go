//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
	"log"
	"net"
	"os"
	"time"
)

// Keep a private channel for the session. Elevated code receives only the
// validated target address, local port and disposable interface name.
func openTunnel(target string, port int, routes []string) (func() error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("bypass-tun-%x", id)
	var owner helper.TUNOwner
	result, err := owner.Request(helper.Request{Type: helper.OpTUNCreate, Name: name, Target: target, Port: port, Routes: routes}, func() (*helper.ChannelServer, error) {
		return windows.OpenChannel(exe, windows.ElevatedLauncher(exe))
	})
	if err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, errors.New(result.Error)
	}
	return owner.ReleaseAll, nil
}

func startSplitBridge(p *splitPlan, port int, _ map[string]any) (func() error, func() bool, error) {
	exe, err := os.Executable()
	if err != nil {
		log.Printf("split bridge helper: name=%s stage=helper_unavailable err=%v", p.name, err)
		return nil, nil, stageWrap(daemon.ExecutorStageHelperUnavailable, err)
	}
	t0 := time.Now()
	var owner helper.TUNOwner
	result, err := owner.Request(helper.Request{Type: helper.OpTUNCreate, Name: p.name, Port: port, Split: true}, func() (*helper.ChannelServer, error) { return windows.OpenChannel(exe, windows.ElevatedLauncher(exe)) })
	elapsed := time.Since(t0).Milliseconds()
	if err != nil {
		log.Printf("split bridge helper: name=%s stage=helper_unavailable elapsed=%dms err=%v", p.name, elapsed, err)
		return nil, nil, stageWrap(daemon.ExecutorStageHelperUnavailable, err)
	}
	if !result.OK {
		// result.Error приходит строкой из helper'а: переводим известные
		// сообщения в безопасные коды стадии, текст ошибки сохраняем.
		log.Printf("split bridge helper: name=%s ok=false elapsed=%dms err=%q", p.name, elapsed, result.Error)
		return nil, nil, splitBridgeHelperError(result.Error)
	}
	log.Printf("split bridge helper: name=%s ok=true elapsed=%dms", p.name, elapsed)
	return owner.ReleaseAll, func() bool { _, err := net.InterfaceByName(p.name); return err == nil }, nil
}

// openFullTunnel — полный туннель (P1.4.2): TUN ловит весь трафик кроме
// exclude; финальный outbound — локальный SOCKS-прокси на port.
func openFullTunnel(port int, exclude []string) (func() error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("bypass-tun-%x", id)
	var owner helper.TUNOwner
	result, err := owner.Request(helper.Request{Type: helper.OpTUNCreate, Name: name, Port: port, Full: true, Exclude: exclude}, func() (*helper.ChannelServer, error) {
		return windows.OpenChannel(exe, windows.ElevatedLauncher(exe))
	})
	if err != nil {
		return nil, err
	}
	if !result.OK {
		return nil, errors.New(result.Error)
	}
	return owner.ReleaseAll, nil
}

// openFullTunnelWith adapts the common full-tunnel call to the Windows helper,
// which resolves its own component directory.
func openFullTunnelWith(ctx context.Context, dir, registry string, managed, leased bool, iface string, port int, exclude []string) (func() error, string, error) {
	_ = ctx
	release, err := openFullTunnel(port, exclude)
	return release, "", err
}
