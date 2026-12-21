package daemon

// Пробуждение оркестратора маршрутизации (P0.2.2): мутации настроек через
// settings.patch будят такт routingLoop; до появления цикла (P0.4.3)
// отправка в буферный канал безопасна и не блокирует.

// wakeRouting — неблокирующая отправка сигнала пробуждения (буфер 1:
// повторные сигналы не копятся, такт и так читает актуальное состояние).
func (s *Server) wakeRouting() {
	// Смена профиля/политики аннулирует pending-токены подтверждения.
	if a := s.liveReach.Load(); a != nil {
		a.invalidateActions("policy_changed")
	}
	select {
	case s.routingWake <- struct{}{}:
	default:
	}
}
