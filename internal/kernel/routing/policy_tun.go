package routing

// TUN (P1.4): желаемый tun_enabled ≠ наблюдаемый TUN → ActTunStart/
// ActTunStop (демон применяет через reconfigure: исполнитель
// перезапускается с FullTunnel). При включённом TUN zapret не
// используется: запущенный zapret останавливается; системный прокси
// снимается (демон, routingTickProxy).

func policyTun(in Input) []Action {
	desired, observed := in.Settings.TunEnabled, in.Services.Tun
	if desired == observed {
		return nil
	}
	if desired {
		var actions []Action
		if in.Services.Zapret && !in.Settings.TunSplit {
			actions = append(actions, Action{Kind: ActServiceStop, Target: "zapret", Reason: "tun_on"})
		}
		actions = append(actions, Action{Kind: ActTunStart, Reason: "tun_on"})
		return actions
	}
	return []Action{{Kind: ActTunStop, Reason: "tun_off"}}
}
