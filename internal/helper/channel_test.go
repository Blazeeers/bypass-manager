package helper

import "testing"

// TestChannelRoundTrip — демон (ChannelServer) ↔ хэлпер (ChannelClient):
// аутентификация токеном, запрос операции, результат от хэлпера.
func TestChannelRoundTrip(t *testing.T) {
	srv, err := NewChannelServer()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	accepted := make(chan error, 1)
	go func() { accepted <- srv.Accept() }()
	b := &fakeBackend{}
	go ChannelClient(srv.Addr(), srv.Token(), b)
	if err := <-accepted; err != nil {
		t.Fatalf("accept: %v", err)
	}
	res, err := srv.Request(Request{Type: OpTUNCreate, Name: "bypass-tun"})
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if !res.OK || res.Type != OpTUNCreate {
		t.Errorf("результат = %+v", res)
	}
	if len(b.tunCreated) != 1 || b.tunCreated[0] != "bypass-tun" {
		t.Errorf("бэкенд хэлпера = %v", b.tunCreated)
	}
}

// TestChannelTokenReject — чужой токен отклоняется (подключение закрыто).
func TestChannelTokenReject(t *testing.T) {
	srv, err := NewChannelServer()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	accepted := make(chan error, 1)
	go func() { accepted <- srv.Accept() }()
	go ChannelClient(srv.Addr(), "wrong-token", &fakeBackend{})
	if err := <-accepted; err == nil {
		t.Error("чужой токен должен отклоняться")
	}
}

// TestChannelRequestWithoutAccept — запрос до подключения хэлпера — ошибка
// (без паники, без ложного успеха).
func TestChannelRequestWithoutAccept(t *testing.T) {
	srv, err := NewChannelServer()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if _, err := srv.Request(Request{Type: OpTUNCreate}); err == nil {
		t.Error("запрос без подключения хэлпера должен отклоняться")
	}
}

// Real channel and two distinct requests. Waiting for EOF synchronizes reads
// of the fake backend with the helper goroutine.
func TestTUNOwnerLifecycle(t *testing.T) {
	for _, cleanup := range []bool{false, true} {
		var owner TUNOwner
		b := &fakeBackend{}
		done := make(chan error, 1)
		launches := 0
		open := func() (*ChannelServer, error) {
			launches++
			srv, err := NewChannelServer()
			if err != nil {
				return nil, err
			}
			go func() { done <- ChannelClient(srv.Addr(), srv.Token(), b) }()
			if err := srv.Accept(); err != nil {
				srv.Close()
				return nil, err
			}
			return srv, nil
		}
		req := Request{Type: OpTUNCreate, Name: "bypass-tun"}
		if res, err := owner.Request(req, open); err != nil || !res.OK {
			t.Fatal(res, err)
		}
		if _, err := owner.Request(req, open); err == nil {
			t.Fatal("duplicate create")
		}
		req.Type = OpTUNRemove
		if cleanup {
			if err := owner.ReleaseAll(); err != nil {
				t.Fatal(err)
			}
		} else if res, err := owner.Request(req, open); err != nil || !res.OK {
			t.Fatal(res, err)
		}
		if _, err := owner.Request(req, open); err == nil {
			t.Fatal("duplicate release")
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if launches != 1 || len(b.tunCreated) != 1 || len(b.tunRemoved) != 1 {
			t.Fatal(launches, b)
		}
	}
}
