//go:build linux

package main

import (
	"context"
	"syscall"
	"time"
)

// linuxNetworkEvents — события ОС о смене ссылок, адресов и маршрутов через
// netlink-сокет (AF_NETLINK, NETLINK_ROUTE; stdlib syscall, без cgo и
// внешних зависимостей). Уведомления: RTMGRP_LINK | RTMGRP_IPV4_IFADDR |
// RTMGRP_IPV6_IFADDR | RTMGRP_IPV4_ROUTE | RTMGRP_IPV6_ROUTE. Серия
// объединяется потребителем (daemon.networkEventLoop). Если сокет
// недоступен, канал закрывается и остаётся резервный опрос.
//
// Сокет неблокирующий: читатель сам опрашивает его с короткой паузой и
// проверяет ctx, поэтому отмена ctx гарантированно завершает чтение без
// закрытия дескриптора из чужой горутины (close из другого потока не будит
// блокирующий recvfrom на Linux и допускал бы повторный close при гонке).
// Дескриптор закрывается ровно один раз — в defer читателя.
func linuxNetworkEvents(ctx context.Context) <-chan struct{} {
	out := make(chan struct{}, 1)
	const groups = (1 << 0) | // RTMGRP_LINK
		(1 << 4) | // RTMGRP_IPV4_IFADDR
		(1 << 6) | // RTMGRP_IPV4_ROUTE
		(1 << 8) | // RTMGRP_IPV6_IFADDR
		(1 << 10) // RTMGRP_IPV6_ROUTE
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		close(out)
		return out
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		syscall.Close(fd)
		close(out)
		return out
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: groups}); err != nil {
		syscall.Close(fd)
		close(out)
		return out
	}
	go func() {
		defer close(out)
		defer syscall.Close(fd) // единственное закрытие дескриптора
		buf := make([]byte, 8192)
		for {
			if ctx.Err() != nil {
				return
			}
			_, _, err := syscall.Recvfrom(fd, buf, syscall.MSG_DONTWAIT)
			if err == syscall.EAGAIN || err == syscall.EWOULDBLOCK {
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if err != syscall.EINTR {
					// Неожиданная ошибка чтения: не крутимся вхолостую,
					// даём шанс восстановиться или завершиться по ctx.
					select {
					case <-ctx.Done():
						return
					case <-time.After(100 * time.Millisecond):
					}
				}
				continue
			}
			if ctx.Err() != nil {
				return
			}
			select {
			case out <- struct{}{}:
			default:
			}
		}
	}()
	return out
}
