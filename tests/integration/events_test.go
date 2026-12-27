package integration

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Blazeeers/bypass-manager/internal/client"
	"github.com/Blazeeers/bypass-manager/internal/daemon"
	"github.com/Blazeeers/bypass-manager/internal/kernel/operations"
	"github.com/Blazeeers/bypass-manager/internal/protocol"
	"github.com/Blazeeers/bypass-manager/internal/storage"
)

func TestDaemonEventChannel(t *testing.T) {
	srv, dir := startServer(t)
	srv.Bus().Publish("test.one", map[string]any{"n": 1})
	srv.Bus().Publish("test.two", nil)

	old, err := client.ResumeEvents(dir, "previous", 1)
	if err == nil {
		old.Close()
		t.Fatal("accepted stale instance")
	}
	var perr *protocol.Error
	if !errors.As(err, &perr) || perr.Kind != protocol.KindResyncRequired {
		t.Fatal(err)
	}
	// Канал событий: догонка + живой стрим.
	es, err := client.DialEvents(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	srv.Bus().Publish("live.event", "x")

	// Служебные события (первый такт оркестратора при старте публикует
	// automation.action/routing.changed) в счёт не берём: ждём именно три
	// нужных топика.
	topics := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(topics) < 3 {
		select {
		case params, ok := <-es.Events():
			if !ok {
				t.Fatalf("событийный канал закрыт: %v", topics)
			}
			topic, _ := params["topic"].(string)
			switch topic {
			case "test.one", "test.two", "live.event":
				topics[topic] = true
			}
		case <-deadline:
			t.Fatalf("не все события получены: %v", topics)
		}
	}
	for _, want := range []string{"test.one", "test.two", "live.event"} {
		if !topics[want] {
			t.Errorf("нет события %q: %v", want, topics)
		}
	}
}

// TestDaemonEventResync — after_seq вне буфера: RESYNC_REQUIRED.
func TestDaemonEventResync(t *testing.T) {
	srv, dir := startServer(t)
	srv.Bus().Publish("old", nil)
	// Буфер непуст: after_seq далеко в прошлом — вне буфера.
	es, err := client.DialEvents(dir, -1000000)
	if err == nil {
		es.Close()
		t.Fatal("ожидался отказ RESYNC_REQUIRED")
	}
}

// awaitEvent — следующее событие с тайм-аутом.
func awaitEvent(t *testing.T, es *client.EventStream) map[string]any {
	t.Helper()
	select {
	case ev, ok := <-es.Events():
		if !ok {
			t.Fatal("канал событий закрыт")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("тайм-аут ожидания события")
		return nil
	}
}

// TestAuditEventsE01 — E01: изменение между снимком и подпиской (догонка по
// курсору снимка), повтор события (переподписка с тем же курсором) и старое
// поколение (устаревший instance_id) — RESYNC_REQUIRED.
func TestAuditEventsE01(t *testing.T) {
	srv, dir := startServer(t)
	c := dial(t, dir)
	if _, e := c.Hello("e01", "1", protocol.ChannelCommands, c.Token(dir)); e != nil {
		t.Fatal(e)
	}
	snap, cerr := c.Call("state.get", nil)
	if cerr != nil {
		t.Fatal(cerr)
	}
	cur, _ := snap["event_seq"].(json.Number)
	base, err := cur.Int64()
	if err != nil {
		t.Fatal(err)
	}
	// Изменение между снимком и подпиской.
	srv.Bus().Publish("e01.change", nil)
	es, e := client.ResumeEvents(dir, srv.InstanceID(), base)
	if e != nil {
		t.Fatal(e)
	}
	defer es.Close()
	if ev := awaitEvent(t, es); ev["topic"] != "e01.change" {
		t.Errorf("догонка = %v, хотим e01.change", ev)
	}
	// Повтор события: переподписка с тем же курсором — то же событие.
	es2, e := client.ResumeEvents(dir, srv.InstanceID(), base)
	if e != nil {
		t.Fatal(e)
	}
	defer es2.Close()
	if ev := awaitEvent(t, es2); ev["topic"] != "e01.change" {
		t.Errorf("повтор = %v, хотим e01.change", ev)
	}
	// Старое поколение: устаревший instance_id — RESYNC_REQUIRED.
	_, e = client.ResumeEvents(dir, "stale-instance", base)
	if e == nil {
		t.Fatal("устаревший instance принят")
	}
	var perr *protocol.Error
	if !errors.As(e, &perr) || perr.Kind != protocol.KindResyncRequired {
		t.Errorf("устаревший instance = %v, хотим RESYNC_REQUIRED", e)
	}
}

// TestAuditEventsE02 — E02: быстрый клиент получает поток без потерь; Stop
// завершается, не ожидая подписчика (активная подписка не блокирует остановку).
func TestAuditEventsE02(t *testing.T) {
	srv, dir := startServer(t)
	fast, e := client.DialEvents(dir, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer fast.Close()
	const n = 50
	for i := 0; i < n; i++ {
		srv.Bus().Publish("e02.progress", i)
	}
	seen := 0
	deadline := time.After(3 * time.Second)
	for seen < n {
		select {
		case _, ok := <-fast.Events():
			if !ok {
				t.Fatalf("канал закрыт на %d/%d", seen, n)
			}
			seen++
		case <-deadline:
			t.Fatalf("быстрый клиент получил %d/%d", seen, n)
		}
	}
	// Stop не ждёт подписчика.
	done := make(chan struct{})
	go func() { srv.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop ждёт подписчика")
	}
}

// waitBusQuiet — ждёт, пока шина затихнет (нет событий в течение quiet):
// первый такт оркестратора при старте демона публикует automation.action/
// routing.changed асинхронно, тестам границ нужна детерминированная история.
func waitBusQuiet(t *testing.T, srv *daemon.Server, quiet time.Duration) {
	t.Helper()
	sub, err := srv.Bus().Subscribe(0, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Bus().Unsubscribe(sub)
	last := time.Now()
	deadline := time.Now().Add(3 * time.Second)
	for {
		select {
		case <-sub.Events():
			last = time.Now()
		case <-time.After(time.Until(last.Add(quiet))):
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("шина не затихла")
		}
	}
}

// TestAuditEventsE03 — E03: догонка на границе 256/257 (после курсора ровно
// MaxEventQueue событий — ок, на одно больше — RESYNC_REQUIRED), вытеснение
// истории (после MaxEventBuffer старый курсор — RESYNC_REQUIRED) и перезапуск
// демона (старый instance_id — RESYNC_REQUIRED).
func TestAuditEventsE03(t *testing.T) {
	srv, dir := startServer(t)
	waitBusQuiet(t, srv, 100*time.Millisecond)
	id := srv.InstanceID()
	// Граница 256/257: буфер 1024 — 257 событий помещаются. Первый такт
	// оркестратора при старте публикует события асинхронно: курсор берём от
	// фактического последнего seq (проба), а не от единицы.
	for i := 0; i < protocol.MaxEventQueue+1; i++ {
		srv.Bus().Publish("e03.b", i)
	}
	probe := srv.Bus().Publish("e03.probe", nil)
	// afterSeq=probe-256: после курсора ровно 256 событий — догонка разрешена.
	es, e := client.ResumeEvents(dir, id, probe.Seq-int64(protocol.MaxEventQueue))
	if e != nil {
		t.Fatalf("догонка 256: %v", e)
	}
	es.Close()
	// afterSeq=probe-257: 257 событий — RESYNC_REQUIRED.
	if _, e := client.ResumeEvents(dir, id, probe.Seq-int64(protocol.MaxEventQueue)-1); e == nil {
		t.Fatal("догонка 257 принята, хотим RESYNC_REQUIRED")
	}
	// Вытеснение истории: буфер переполнен, старый курсор — RESYNC_REQUIRED.
	for i := 0; i < protocol.MaxEventBuffer; i++ {
		srv.Bus().Publish("e03.fill", i)
	}
	if _, e := client.ResumeEvents(dir, id, 0); e == nil {
		t.Fatal("старый курсор после вытеснения принят, хотим RESYNC_REQUIRED")
	}
	// Перезапуск демона: старый instance_id — RESYNC_REQUIRED.
	srv.Stop()
	srv2, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Stop)
	if _, e := client.ResumeEvents(dir, id, 0); e == nil {
		t.Fatal("старый instance после перезапуска принят, хотим RESYNC_REQUIRED")
	}
}

// TestAuditEventsE04 — E04: состояние — источник истины для сверки. После
// перезапуска (события до перезапуска не доставлены) клиент сверяется по
// state.get (курсор event_seq) и возобновляет поток с актуального instance_id.
func TestAuditEventsE04(t *testing.T) {
	srv, dir := startServer(t)
	// Состояние сохранено, событие опубликовано (доставка — после сохранения).
	srv.Bus().Publish("e04.before", nil)
	srv.Stop()
	srv2, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Stop)
	// Сверка по состоянию: курсор из state.get, актуальный instance_id.
	c := dial(t, dir)
	if _, e := c.Hello("e04", "1", protocol.ChannelCommands, c.Token(dir)); e != nil {
		t.Fatal(e)
	}
	snap, cerr := c.Call("state.get", nil)
	if cerr != nil {
		t.Fatal(cerr)
	}
	if snap["instance_id"] != srv2.InstanceID() {
		t.Fatalf("instance_id = %v, хотим %v", snap["instance_id"], srv2.InstanceID())
	}
	cur, _ := snap["event_seq"].(json.Number)
	base, err := cur.Int64()
	if err != nil {
		t.Fatal(err)
	}
	// Возобновление с актуального курсора: новое событие доставляется.
	es, e := client.ResumeEvents(dir, srv2.InstanceID(), base)
	if e != nil {
		t.Fatal(e)
	}
	defer es.Close()
	srv2.Bus().Publish("e04.after", nil)
	if ev := awaitEvent(t, es); ev["topic"] != "e04.after" {
		t.Errorf("событие = %v, хотим e04.after", ev)
	}
}

// TestAuditEventsE04Crash — E04 аварийное завершение: запись (намерение
// pending + starting) до публикации события, затем обрыв процесса. Загрузка
// того же каталога: ID операции в журнале (итог не зафиксирован), состояние
// recovery (сверка старта), повторного эффекта нет (повтор не переигрывает).
func TestAuditEventsE04Crash(t *testing.T) {
	srv, dir := startServer(t)
	// Запись: намерение pending + starting (до публикации события).
	params := map[string]any{"operation_id": "e04-crash", "expected_config_rev": json.Number("0")}
	j := storage.NewJournal(dir)
	if err := j.Append(map[string]any{
		"operation_id": "e04-crash", "method": "connection.start",
		"status": "pending", "digest": operations.Fingerprint(params),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Store().Save(func(st *storage.State) {
		st.Data["connection"] = map[string]any{
			"status": "starting", "generation": 1, "observation": "pending",
		}
	}); err != nil {
		t.Fatal(err)
	}
	// Аварийное завершение до публикации: событие не опубликовано.
	srv.Stop()
	// Загрузка того же каталога.
	srv2, err := daemon.NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv2.Stop)
	c2 := dial(t, dir)
	if _, e := c2.Hello("e04c", "1", protocol.ChannelCommands, c2.Token(dir)); e != nil {
		t.Fatal(e)
	}
	// Состояние: recovery (сверка старта), не running — эффект не переисполнен.
	snap, e := c2.Call("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	data, _ := snap["data"].(map[string]any)
	conn, _ := data["connection"].(map[string]any)
	if conn["status"] != "recovery" {
		t.Errorf("состояние = %v, хотим recovery", conn)
	}
	if conn["observation"] != "startup_reconcile" {
		t.Errorf("observation = %v, хотим startup_reconcile", conn["observation"])
	}
	// ID операции: в журнале, итог не зафиксирован (pending).
	rec, err := j.FindOperation("e04-crash")
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		t.Fatal("ID операции не найден в журнале")
	}
	if st, _ := rec["status"].(string); st != "pending" {
		t.Errorf("status = %q, хотим pending (итог не зафиксирован)", st)
	}
	// Повторного эффекта нет: повтор с тем же ID и параметрами — сверка
	// (OUTCOME_UNKNOWN), а не новое исполнение.
	_, e = c2.Call("connection.start", params)
	if e == nil || e.Kind != protocol.KindOutcomeUnknown {
		t.Errorf("повтор = %v, хотим OUTCOME_UNKNOWN (сверка, без повторного эффекта)", e)
	}
}

// TestAuditEventsStopLatencyUnderLoad — задержка Stop под событийной нагрузкой
// (серия циклов: старт → поток событий → Stop), перцентили замера.
func TestAuditEventsStopLatencyUnderLoad(t *testing.T) {
	const cycles = 8
	samples := make([]time.Duration, 0, cycles)
	for i := 0; i < cycles; i++ {
		dir := t.TempDir()
		srv, err := daemon.NewServer(dir)
		if err != nil {
			t.Fatal(err)
		}
		srv.SetWorkerSpawn(fakeSpawn)
		if err := srv.Start(); err != nil {
			t.Fatal(err)
		}
		es, e := client.DialEvents(dir, 0)
		if e != nil {
			t.Fatal(e)
		}
		for j := 0; j < 100; j++ {
			srv.Bus().Publish("load.progress", j)
		}
		// Небольшая нагрузка на чтение, затем Stop без ожидания подписчика.
		go func() {
			for range es.Events() {
			}
		}()
		start := time.Now()
		srv.Stop()
		samples = append(samples, time.Since(start))
		es.Close()
	}
	sorted := append([]time.Duration(nil), samples...)
	for a := 1; a < len(sorted); a++ {
		for b := a; b > 0 && sorted[b] < sorted[b-1]; b-- {
			sorted[b], sorted[b-1] = sorted[b-1], sorted[b]
		}
	}
	pick := func(q float64) time.Duration { return sorted[int(q*float64(len(sorted)-1))] }
	t.Logf("Stop под событийной нагрузкой ×%d: p50=%v p95=%v p99=%v", cycles, pick(0.5), pick(0.95), pick(0.99))
}

func TestResumeFromSnapshot(t *testing.T) {
	srv, dir := startServer(t)
	waitBusQuiet(t, srv, 100*time.Millisecond)
	before := srv.Bus().Publish("before", nil)
	c := dial(t, dir)
	if _, e := c.Hello("test", "1", protocol.ChannelCommands, c.Token(dir)); e != nil {
		t.Fatal(e)
	}
	snap, e := c.Call("state.get", nil)
	if e != nil {
		t.Fatal(e)
	}
	id, ok := snap["instance_id"].(string)
	if !ok || id != srv.InstanceID() {
		t.Fatal(snap)
	}
	cursor, ok := snap["event_seq"].(json.Number)
	if !ok {
		t.Fatal(snap)
	}
	seq, err := cursor.Int64()
	// Первый такт оркестратора при старте публикует события асинхронно:
	// курсор снимка должен быть не старше последнего опубликованного события.
	if err != nil || seq < before.Seq {
		t.Fatal(cursor)
	}
	srv.Bus().Publish("after", nil)
	stream, err := client.ResumeEvents(dir, id, seq)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	select {
	case ev := <-stream.Events():
		if ev["topic"] != "after" {
			t.Fatal(ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event missing")
	}
}
