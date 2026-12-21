package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/Blazeeers/bypass-manager/internal/helper"
	"github.com/Blazeeers/bypass-manager/internal/platform/windows"
	"os"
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

// openSplitTunnel — захват с политикой (tun_split). Пока платформа не умеет
// привязывать транспортные сокеты движка к физическому выходу (защита от
// рекурсивного захвата direct-исходящих), адаптер отказывает до любых
// изменений системы: capability_missing. Маршруты основной машины не
// трогаются.
func openSplitTunnel(port int, exclude []string) (func() error, error) {
	return nil, &capabilityMissingError{Feature: "tun_split on windows: loop-free direct-exit binding is not implemented"}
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
