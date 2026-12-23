package daemon

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/domain/quality"
	d "github.com/Blazeeers/bypass-manager/internal/domain/reachability"
	"github.com/Blazeeers/bypass-manager/internal/domain/routing"
	"github.com/Blazeeers/bypass-manager/internal/kernel"
	kr "github.com/Blazeeers/bypass-manager/internal/kernel/reachability"
)

// fakeSnapshotDetector — детектор сети со снимком §5 и, по желанию, каналом
// событий ОС (NetworkEventSource). Current выводится из снимка для
// совместимого интерфейса.
type fakeSnapshotDetector struct {
	mu      sync.Mutex
	snap    routing.NetworkSnapshot
	events  chan struct{}
	samples atomic.Int64
}

func (f *fakeSnapshotDetector) set(s routing.NetworkSnapshot) {
	f.mu.Lock()
	f.snap = s
	f.mu.Unlock()
}

func (f *fakeSnapshotDetector) Snapshot(ctx context.Context) routing.NetworkSnapshot {
	f.samples.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeSnapshotDetector) Current(ctx context.Context) (string, string, string) {
	s := f.Snapshot(ctx)
	return s.SSID, s.Gateway, s.MAC
}

func (f *fakeSnapshotDetector) Watch(ctx context.Context) <-chan struct{} {
	if f.events == nil {
		return nil
	}
	return f.events
}

func (f *fakeSnapshotDetector) notify() {
	select {
	case f.events <- struct{}{}:
	default:
	}
}

func snapWiFi() routing.NetworkSnapshot {
	return routing.NetworkSnapshot{
		SSID: "home", Interface: "Wi-Fi", InterfaceIndex: 12,
		DefaultRoutes: []routing.DefaultRoute{{Family: "4", Gateway: "192.168.1.1", Interface: "Wi-Fi", IfIndex: 12, Metric: 20}},
		Addresses:     []string{"192.168.1.50/24"},
		DNS:           []string{"192.168.1.1"},
	}
}

func snapBothEthernetBest() routing.NetworkSnapshot {
	return routing.NetworkSnapshot{
		SSID: "home", Interface: "Ethernet", InterfaceIndex: 7, Gateway: "192.168.1.1",
		DefaultRoutes: []routing.DefaultRoute{
			{Family: "4", Gateway: "192.168.1.1", Interface: "Wi-Fi", IfIndex: 12, Metric: 55},
			{Family: "4", Gateway: "192.168.1.1", Interface: "Ethernet", IfIndex: 7, Metric: 25},
		},
		Addresses: []string{"192.168.1.60/24"},
		DNS:       []string{"192.168.1.1", "1.1.1.1"},
	}
}

func countNetworkChanged(sub *kernel.Subscription) int {
	return len(eventsOfType(busEvents(sub), "networks.changed"))
}

// TestNetworkChangeWiFiEthernetOfflineReturn — §5: Wi-Fi→Ethernet при обоих
// активных (меняется исходный маршрут/индекс, шлюз тот же), исчезновение и
// возврат сети, новый адрес при том же имени, DNS, игнор собственного TUN.
func TestNetworkChangeWiFiEthernetOfflineReturn(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	det := &fakeSnapshotDetector{}
	det.set(snapWiFi())
	s.SetNetworkDetector(det)
	sub, e := s.bus.Subscribe(s.bus.LatestSeq(), 64)
	if e != nil {
		t.Fatal(e)
	}
	defer s.bus.Unsubscribe(sub)

	s.networkTick()
	current := s.currentNetworkKey()
	if current == "" || current == routing.OfflineNetworkKey {
		t.Fatalf("ключ Wi-Fi не зафиксирован: %q", current)
	}

	// Ещё один такт без изменений — не переход.
	s.networkTick()
	if got := s.currentNetworkKey(); got != current {
		t.Fatalf("ключ изменился без смены сети: %q", got)
	}

	// Wi-Fi→Ethernet: оба активны, лучший маршрут теперь Ethernet.
	det.set(snapBothEthernetBest())
	s.networkTick()
	keyEth := s.currentNetworkKey()
	if keyEth == current || keyEth == routing.OfflineNetworkKey {
		t.Fatalf("Wi-Fi→Ethernet не сменил ключ: %q", keyEth)
	}
	// Тот же снимок + маршрут/адрес собственного TUN — не смена.
	withTUN := snapBothEthernetBest()
	withTUN.DefaultRoutes = append([]routing.DefaultRoute{{Family: "4", Gateway: "198.18.0.1", Interface: "bypass-tun-abcd", IfIndex: 77, Metric: 1}}, withTUN.DefaultRoutes...)
	det.set(withTUN)
	s.networkTick()
	if got := s.currentNetworkKey(); got != keyEth {
		t.Fatalf("изменение собственного TUN сменило ключ: %q != %q", got, keyEth)
	}
	// Смена DNS при том же интерфейсе/адресе — смена.
	dnsChanged := snapBothEthernetBest()
	dnsChanged.DNS = []string{"192.168.1.1", "8.8.8.8"}
	det.set(dnsChanged)
	s.networkTick()
	keyDNS := s.currentNetworkKey()
	if keyDNS == keyEth {
		t.Fatal("смена DNS не изменила ключ сети")
	}
	// Новый адрес при том же имени интерфейса — смена.
	addrChanged := snapBothEthernetBest()
	addrChanged.DNS = dnsChanged.DNS
	addrChanged.Addresses = []string{"192.168.1.99/24"}
	det.set(addrChanged)
	s.networkTick()
	keyAddr := s.currentNetworkKey()
	if keyAddr == keyDNS {
		t.Fatal("новый адрес при том же имени интерфейса не изменил ключ")
	}
	// Исчезновение сети → offline-ключ; возврат → снова рабочий ключ.
	det.set(routing.NetworkSnapshot{})
	s.networkTick()
	if got := s.currentNetworkKey(); got != routing.OfflineNetworkKey {
		t.Fatalf("исчезновение сети: ключ %q, хотим %q", got, routing.OfflineNetworkKey)
	}
	det.set(snapWiFi())
	s.networkTick()
	if got := s.currentNetworkKey(); got != current {
		t.Fatalf("возврат сети: ключ %q, хотим прежний %q", got, current)
	}
	// Publish кладёт событие в очередь подписчика синхронно.
	time.Sleep(20 * time.Millisecond)
	if n := countNetworkChanged(sub); n != 6 {
		t.Fatalf("networks.changed = %d, хотим 6 (wifi, eth, dns, addr, offline, return)", n)
	}
}

// TestNetworkChangeResetsEstimatesAndRejectsStale — §5: смена сети
// увеличивает поколение, отменяет/отбрасывает устаревшие проверки,
// сбрасывает оценки прежней сети (Tracker, классификатор, гистерезис
// путей/узлов, выбор выхода) и не даёт старому ответу вернуть старый
// маршрут; политика (строгие запреты) и закрепление сохраняются.
func TestNetworkChangeResetsEstimatesAndRejectsStale(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	det := &fakeSnapshotDetector{}
	det.set(snapWiFi())
	s.SetNetworkDetector(det)
	s.networkTick()
	keyA := s.currentNetworkKey()
	if a.networkID() != keyA || keyA == "" {
		t.Fatalf("сеть A не установлена: network=%q key=%q", a.networkID(), keyA)
	}
	epochA := a.Epoch()
	// Оценки прежней сети: пассивный трекер, классификатор, гистерезис путей
	// и узлов, выбор альтернативного выхода, деградация direct.
	tr := a.qualityTracker()
	kOld, ok := a.qualityKey("old.example:443", "direct", false)
	if !ok {
		t.Fatal("нет ключа качества")
	}
	now := clk.now()
	clk.set(now)
	tr.OnDemand(kOld, quality.DirDownload, true)
	tr.OnBytes(kOld, quality.DirDownload, 64<<10, now)
	tr.OnOpenError(kOld)
	if _, ok := tr.Quality(kOld, now.Add(5*time.Second)); !ok {
		t.Fatal("трекер не принял данные старой сети")
	}
	kAlt, _ := a.qualityKey("old.example:443", "proxy", false)
	a.alt.mu.Lock()
	a.alt.choices = map[quality.Key]alternateChoice{kAlt: {exit: AlternateExit{ID: "B", Tag: "alt-b"}, until: now.Add(time.Hour)}}
	a.alt.samples = map[quality.Key]map[quality.NodeID]exitSample{kOld: {"proxy": {observed: now, samples: 3}}}
	a.alt.mu.Unlock()
	a.qualityMu.Lock()
	a.degradations = map[quality.Key]degradation{kOld: {at: now, corr: "c1", pending: true}}
	a.qualityMu.Unlock()
	a.sampleMu.Lock()
	a.sampleDemand = map[quality.Key][2]bool{kOld: {true, true}}
	a.sampleBulk = map[uint64][2]bool{1: {true, true}}
	a.sampleBulkAt = map[uint64][2]time.Time{1: {now, now}}
	a.sampleMu.Unlock()
	a.nr.mu.Lock()
	a.nr.endpoints = map[quality.Key]*endpointRank{kOld: {path: "proxy", rank: quality.NewRankState(), seen: now}}
	a.nr.path = "proxy"
	a.nr.nodeRank = quality.NewRankState()
	nodeRankBefore := a.nr.nodeRank
	a.nr.degradeSince = now
	a.nr.pinned = "A"
	a.nr.mu.Unlock()
	a.nr.switchBud.RecordSwitch(now)
	policyBefore := a.policy

	// Активная проба старой сети в полёте: Check блокируется до смены сети.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	a.Check = func(ctx context.Context, host, tag string) (bool, bool) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return true, true
		case <-ctx.Done():
			return false, false
		}
	}
	oldKey, err := d.NewEndpointKey(a.networkID(), a.policyID, "default", d.TransportTCP, "probe.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	probeDone := make(chan kr.ProbeResult, 1)
	go func() { probeDone <- a.Probe(context.Background(), oldKey, d.PathDirect) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("активная проба не началась")
	}

	// Смена сети: Wi-Fi→Ethernet.
	det.set(snapBothEthernetBest())
	s.networkTick()
	keyB := s.currentNetworkKey()
	if keyB == keyA || a.networkID() != keyB || a.Epoch() != epochA+1 {
		t.Fatalf("переход не применён: key=%q/%q epoch=%d→%d", a.networkID(), keyB, epochA, a.Epoch())
	}
	// Устаревшая проба завершается после смены сети — её ответ не принят.
	close(release)
	select {
	case res := <-probeDone:
		if res.OK {
			t.Fatalf("устаревший ответ пробы принят: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("проба не завершилась")
	}

	// Оценки прежней сети сброшены.
	if keys := tr.Keys(); len(keys) != 0 {
		t.Fatalf("трекер сохранил оценки прежней сети: %v", keys)
	}
	if st := a.classifier.Snapshot(kOld, quality.DirDownload).State; st != quality.StateIdle && st != quality.StateWarming {
		t.Fatalf("классификатор сохранил состояние прежней сети: %v", st)
	}
	a.alt.mu.Lock()
	choices, samples, recs, states := len(a.alt.choices), len(a.alt.samples), len(a.alt.recommend), len(a.alt.states)
	a.alt.mu.Unlock()
	if choices != 0 || samples != 0 || recs != 0 || states != 0 {
		t.Fatalf("альтернативы сохранили прежнюю сеть: choices=%d samples=%d recs=%d states=%d", choices, samples, recs, states)
	}
	a.qualityMu.Lock()
	degs := len(a.degradations)
	a.qualityMu.Unlock()
	if degs != 0 {
		t.Fatalf("деградации прежней сети сохранились: %d", degs)
	}
	a.sampleMu.Lock()
	demand, bulk := len(a.sampleDemand), len(a.sampleBulk)
	a.sampleMu.Unlock()
	if demand != 0 || bulk != 0 {
		t.Fatalf("сэмплы спроса прежней сети сохранились: demand=%d bulk=%d", demand, bulk)
	}
	a.nr.mu.Lock()
	endpoints := len(a.nr.endpoints)
	path := a.nr.path
	degradeSince := a.nr.degradeSince
	rankReset := a.nr.nodeRank != nodeRankBefore && a.nr.nodeRank != nil
	pinned := a.nr.pinned
	a.nr.mu.Unlock()
	if endpoints != 0 || path != "" || !degradeSince.IsZero() || !rankReset || pinned != "A" {
		t.Fatalf("ранжирование не сброшено: endpoints=%d path=%q degradeSince=%v rankReset=%v pinned=%q", endpoints, path, degradeSince, rankReset, pinned)
	}
	if a.policy != policyBefore || !a.policy.DirectAllowed || !a.policy.ProxyAllowed {
		t.Fatalf("политика изменилась при смене сети: %+v", a.policy)
	}
	// Старый выбор выхода не возвращается; новый маршрут — по новой сети.
	if got := a.selectedExit("old.example:443", false); got != "" {
		t.Fatalf("старый выбор выхода вернулся после смены сети: %q", got)
	}
	if got, err := a.Route("old.example:443", false); err != nil || got == "" {
		t.Fatalf("маршрут после смены сети: %q %v", got, err)
	}
	// Новый ключ качества относится к сети B, старых ключей сети A нет.
	kNew, ok := a.qualityKey("old.example:443", "direct", false)
	if !ok || kNew.NetworkID != keyB || kNew.StrategyGeneration != int64(a.Epoch()) || kNew.NetworkID == kOld.NetworkID {
		t.Fatalf("ключ новой сети: %+v (был %+v)", kNew, kOld)
	}
}

// TestNodeRouterIgnoresOtherNetworkEstimates — оценки узлов прежней сети
// (ключи трекера с другим NetworkID "net-*") не участвуют в ранжировании
// новой сети даже если трекер не успел очиститься.
func TestNodeRouterIgnoresOtherNetworkEstimates(t *testing.T) {
	_, a, clk, _ := newRouterSession(t, routerOpts{
		auto: degradeSwitchAuto(t), reach: adaptivePlanReachability(),
		catalog: routerCatalog("A", "B"), engine: "A",
	})
	tr := a.qualityTracker()
	kA := nodeQualityKey("A")
	kA.NetworkID = "net-AAAA"
	kB := nodeQualityKey("B")
	kB.NetworkID = "net-BBBB"
	base := clk.now()
	feedKeyRate(clk, tr, kA, base, 10, 64<<10)
	feedKeyRate(clk, tr, kB, base, 10, 64<<10)
	now := clk.now()
	if got := a.nr.keysForNodeLocked(tr, "A", "net-AAAA"); len(got) != 1 || got[0].NodeID != "A" {
		t.Fatalf("ключи A для сети AAAA: %v", got)
	}
	if got := a.nr.keysForNodeLocked(tr, "A", "net-CCCC"); len(got) != 0 {
		t.Fatalf("ключи сети AAAA приняты для сети CCCC: %v", got)
	}
	if got := a.nr.keysForNodeLocked(tr, "B", "net-AAAA"); len(got) != 0 {
		t.Fatalf("ключи B сети BBBB приняты для сети AAAA: %v", got)
	}
	a.network.Store("net-AAAA")
	cands := a.nr.candidatesLocked(tr, now, "net-AAAA")
	for _, c := range cands {
		if c.ID == "B" && c.HasScore {
			t.Fatalf("оценка B из чужой сети попала в кандидаты AAAA: %+v", c)
		}
		if c.ID == "A" && !c.HasScore {
			t.Fatalf("оценка A своей сети потерялась: %+v", c)
		}
	}
}

// TestNetworkEventDebounceOneReview — серия уведомлений ОС объединяется в
// один пересмотр (одно поколение, одно событие), а тихий опрос после этого
// не повторяет переход.
func TestNetworkEventDebounceOneReview(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	det := &fakeSnapshotDetector{events: make(chan struct{}, 16)}
	det.set(snapWiFi())
	s.SetNetworkDetector(det)
	s.networkDebounceQuiet = 40 * time.Millisecond
	s.networkDebounceMax = 400 * time.Millisecond
	sub, e := s.bus.Subscribe(s.bus.LatestSeq(), 64)
	if e != nil {
		t.Fatal(e)
	}
	defer s.bus.Unsubscribe(sub)
	s.networkTick() // фиксируем сеть A
	if s.currentNetworkKey() == "" {
		t.Fatal("нет исходного ключа")
	}
	_ = countNetworkChanged(sub) // первичная фиксация сети — не смена
	done := make(chan struct{})
	go func() { s.networkEventLoop(); close(done) }()
	t.Cleanup(func() { close(s.stopCh); <-done })

	// Серия из 12 уведомлений: смена сети видна уже в первом.
	det.set(snapBothEthernetBest())
	for i := 0; i < 12; i++ {
		det.notify()
		time.Sleep(2 * time.Millisecond)
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.currentNetworkKey() != routing.NetworkSnapshot(det.Snapshot(context.Background())).StableKey() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := s.currentNetworkKey(); got != snapBothEthernetBest().StableKey() {
		t.Fatalf("событийный пересмотр не применился: ключ %q", got)
	}
	// Ключ сети пишется в хранилище раньше Publish("networks.changed"), и на
	// нагруженной машине между ними проходит время: ждём публикацию с дедлайном.
	changed := 0
	deadline = time.Now().Add(2 * time.Second)
	for {
		changed += countNetworkChanged(sub)
		if changed >= 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if changed != 1 {
		t.Fatalf("networks.changed = %d после серии уведомлений, хотим 1", changed)
	}
	// Даём дождаться возможных лишних пересмотров и шлём ещё уведомления
	// без изменения сети: переходов больше быть не должно.
	for i := 0; i < 3; i++ {
		det.notify()
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	changed += countNetworkChanged(sub)
	if changed != 1 {
		t.Fatalf("networks.changed = %d после серии уведомлений, хотим 1", changed)
	}
	// Повторный опрос без смены сети новых событий не публикует.
	det.notify()
	time.Sleep(120 * time.Millisecond)
	if n := countNetworkChanged(sub); n != 0 {
		t.Fatalf("лишние события networks.changed: %d", n)
	}
}

// TestNetworkEventDebounceMaxWait — непрерывный поток уведомлений не
// откладывает пересмотр бесконечно (верхняя граница окна).
func TestNetworkEventDebounceMaxWait(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	det := &fakeSnapshotDetector{events: make(chan struct{}, 64)}
	det.set(snapWiFi())
	s.SetNetworkDetector(det)
	s.networkDebounceQuiet = 80 * time.Millisecond
	s.networkDebounceMax = 120 * time.Millisecond
	s.networkTick()
	done := make(chan struct{})
	go func() { s.networkEventLoop(); close(done) }()
	t.Cleanup(func() { close(s.stopCh); <-done })
	det.set(snapBothEthernetBest())
	stopFeed := make(chan struct{})
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		for {
			select {
			case <-stopFeed:
				return
			default:
				det.notify()
				time.Sleep(10 * time.Millisecond)
			}
		}
	}()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for s.currentNetworkKey() != snapBothEthernetBest().StableKey() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(stopFeed)
	<-feedDone
	if got := s.currentNetworkKey(); got != snapBothEthernetBest().StableKey() {
		t.Fatalf("непрерывные уведомления не привели к пересмотру за max-окно: %q", got)
	}
}

// TestNetworkSourceDegradationKeepsKey — деградация источника снимка
// (PowerShell отказал → windowsNetInfo возвращает последний удачный
// PowerShell-снимок) не является сменой сети: epoch не растёт, networks.changed
// не публикуется, оценки не сбрасываются. Реальная смена (резерв с другим
// шлюзом) — переход как обычно.
func TestNetworkSourceDegradationKeepsKey(t *testing.T) {
	clk := newFakeQualityClock(time.Unix(degradeBaseUnix, 0).UTC())
	s, a := degradeSession(t, degradeSwitchAuto(t), clk.now, false)
	det := &fakeSnapshotDetector{}
	ps := routing.NetworkSnapshot{
		SSID: "home", Interface: "Ethernet", InterfaceIndex: 7, Gateway: "192.168.1.1",
		DefaultRoutes: []routing.DefaultRoute{
			{Family: "4", Gateway: "192.168.1.1", Interface: "Ethernet", IfIndex: 7, Metric: 25},
			{Family: "6", Gateway: "fe80::1", Interface: "Ethernet", IfIndex: 7, Metric: 30},
		},
		Addresses: []string{"192.168.1.60/24"},
		DNS:       []string{"1.1.1.1", "192.168.1.1"},
	}
	det.set(ps)
	s.SetNetworkDetector(det)
	sub, e := s.bus.Subscribe(s.bus.LatestSeq(), 64)
	if e != nil {
		t.Fatal(e)
	}
	defer s.bus.Unsubscribe(sub)
	s.networkTick()
	key := s.currentNetworkKey()
	epoch := a.Epoch()
	if key == "" || key == routing.OfflineNetworkKey {
		t.Fatalf("начальный ключ: %q", key)
	}
	_ = countNetworkChanged(sub) // первичная фиксация сети — не смена
	// Источник деградировал: windowsNetInfo на том же подключении отдаёт
	// сохранённый PS-снимок (тот же ключ).
	s.networkTick()
	if a.Epoch() != epoch || s.currentNetworkKey() != key {
		t.Fatalf("деградация источника принята за смену сети: epoch %d→%d key=%q", epoch, a.Epoch(), s.currentNetworkKey())
	}
	if n := countNetworkChanged(sub); n != 0 {
		t.Fatalf("деградация источника опубликовала networks.changed: %d", n)
	}
	// Реальная смена: резервный снимок с другим шлюзом/без IPv6/DNS.
	changed := ps
	changed.Gateway = "192.168.1.254"
	changed.DefaultRoutes = []routing.DefaultRoute{{Family: "4", Gateway: "192.168.1.254", Interface: "Ethernet", IfIndex: 7}}
	changed.DNS = nil
	det.set(changed)
	s.networkTick()
	if a.Epoch() != epoch+1 || s.currentNetworkKey() == key {
		t.Fatalf("реальная смена не применена: epoch %d→%d key=%q", epoch, a.Epoch(), s.currentNetworkKey())
	}
	if n := countNetworkChanged(sub); n != 1 {
		t.Fatalf("networks.changed = %d, хотим 1", n)
	}
}

// TestNetworkTickAfterStopNoop — после закрытия stopCh резервный опрос
// (routingWG.Go) не читает снимок и не публикует переходы.
func TestNetworkTickAfterStopNoop(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	det := &fakeSnapshotDetector{events: make(chan struct{}, 1)}
	det.set(snapWiFi())
	s.SetNetworkDetector(det)
	close(s.stopCh)
	s.networkTick()
	s.networkTickFallback()
	time.Sleep(50 * time.Millisecond)
	if n := det.samples.Load(); n != 0 {
		t.Fatalf("после Stop снимок читался: samples=%d", n)
	}
	if k := s.currentNetworkKey(); k != "" {
		t.Fatalf("после Stop зафиксирован ключ %q", k)
	}
}

// TestNetworkEventLoopClosedChannelNoSpin — канал событий ОС закрыт раньше
// ctx (API iphlpapi недоступен → остаёмся на опросе). До исправления
// закрытый канал давал busy-loop: debounce перевзводился на каждой
// итерации и пересмотр откладывался до верхней границы max. После — канал
// снимается из select, срабатывает обычное тихое окно, а затем остаётся
// только резервный опрос.
func TestNetworkEventLoopClosedChannelNoSpin(t *testing.T) {
	t.Run("closed_after_event_uses_quiet_window", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		det := &fakeSnapshotDetector{events: make(chan struct{}, 8)}
		det.set(snapWiFi())
		s.SetNetworkDetector(det)
		s.networkDebounceQuiet = 25 * time.Millisecond
		s.networkDebounceMax = 400 * time.Millisecond
		s.networkTick() // сеть A
		base := s.currentNetworkKey()
		done := make(chan struct{})
		go func() { s.networkEventLoop(); close(done) }()
		t.Cleanup(func() {
			select {
			case <-s.stopCh:
			default:
				close(s.stopCh)
			}
			<-done
		})
		// Одно событие (сеть сменилась на B), затем канал закрывается.
		det.set(snapBothEthernetBest())
		det.notify()
		close(det.events)
		// Тихий debounce — 25 мс; max — 400 мс. До фикса пересмотр
		// откладывался до max (и крутил цикл), после — укладывается в quiet.
		deadline := time.Now().Add(200 * time.Millisecond)
		for s.currentNetworkKey() == base && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		if got := s.currentNetworkKey(); got != snapBothEthernetBest().StableKey() {
			t.Fatalf("после закрытия канала пересмотр не выполнен в тихое окно: ключ %q (был %q)", got, base)
		}
		samples := det.samples.Load()
		time.Sleep(150 * time.Millisecond)
		if got := det.samples.Load(); got != samples {
			t.Fatalf("закрытый канал продолжает пересматривать сеть: samples %d → %d", samples, got)
		}
	})

	t.Run("closed_immediately_fallback_poll_works", func(t *testing.T) {
		s, err := NewServer(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		events := make(chan struct{})
		close(events) // источник событий недоступен сразу
		det := &fakeSnapshotDetector{events: events}
		det.set(snapWiFi())
		s.SetNetworkDetector(det)
		s.networkDebounceQuiet = 20 * time.Millisecond
		s.networkDebounceMax = 100 * time.Millisecond
		done := make(chan struct{})
		go func() { s.networkEventLoop(); close(done) }()
		t.Cleanup(func() {
			select {
			case <-s.stopCh:
			default:
				close(s.stopCh)
			}
			<-done
		})
		time.Sleep(120 * time.Millisecond)
		if n := det.samples.Load(); n != 0 {
			t.Fatalf("закрытый канал без событий вызвал пересмотры: samples=%d", n)
		}
		// Резервный опрос (вызывается из routingLoop) продолжает работать.
		s.networkTickFallback()
		deadline := time.Now().Add(time.Second)
		for det.samples.Load() < 1 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		if det.samples.Load() != 1 {
			t.Fatalf("резервный опрос не сработал после закрытия канала: samples=%d", det.samples.Load())
		}
		if s.currentNetworkKey() == "" {
			t.Fatal("ключ сети не установлен резервным опросом")
		}
		// Дожидаемся конца networkTick (резервный опрос идёт горутиной и
		// держит networkReviewMu до записи бюджета в routing-хранилище).
		deadline = time.Now().Add(time.Second)
		for {
			if s.networkReviewMu.TryLock() {
				s.networkReviewMu.Unlock()
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("резервный опрос не завершился")
			}
			time.Sleep(2 * time.Millisecond)
		}
	})
}

// TestNetworkFallbackRare — у детектора с событиями ОС резервный опрос
// редкий (networkFallbackEvery), у простого — каждый такт.
func TestNetworkFallbackRare(t *testing.T) {
	s, err := NewServer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	det := &fakeSnapshotDetector{events: make(chan struct{}, 1)}
	det.set(snapWiFi())
	s.SetNetworkDetector(det)
	s.networkTickFallback() // резервный опрос идёт вне такта (горутина)
	deadline := time.Now().Add(time.Second)
	for det.samples.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if n := det.samples.Load(); n != 1 {
		t.Fatalf("первый замер: samples=%d", n)
	}
	s.networkTickFallback()
	if n := det.samples.Load(); n != 1 {
		t.Fatalf("резервный опрос не редкий: samples=%d после второго такта", n)
	}
	s.networkLastSample.Store(time.Now().Add(-networkFallbackEvery - time.Second).UnixNano())
	s.networkTickFallback()
	deadline = time.Now().Add(time.Second)
	for det.samples.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if n := det.samples.Load(); n != 2 {
		t.Fatalf("по истечении периода резервный опрос не выполнен: samples=%d", n)
	}
	// Простой детектор (без событий) опрашивается каждый такт, как раньше.
	s2, _ := NewServer(t.TempDir())
	plain := &fakeNetDetector{ssid: "wifi", gateway: "10.0.0.1"}
	s2.SetNetworkDetector(plain)
	s2.networkTickFallback()
	s2.networkTickFallback()
	if s2.currentNetworkKey() == "" {
		t.Fatal("простой детектор не опрошен")
	}
}
