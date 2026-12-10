package egress

import (
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// assertSets fails unless p holds sets equal to want in both directions.
func assertSets(t *testing.T, p *atomic.Pointer[proxyIOSets], want *proxyIOSets) {
	t.Helper()
	got := p.Load()
	if got == nil {
		t.Fatal("pointer holds no sets")
	}
	if !got.rx.Equals(&want.rx) {
		t.Errorf("rx = %v, want %v", got.rx.Encoded(nil), want.rx.Encoded(nil))
	}
	if !got.tx.Equals(&want.tx) {
		t.Errorf("tx = %v, want %v", got.tx.Encoded(nil), want.tx.Encoded(nil))
	}
}

func TestConsumerSession_IdentifyFirstWins(t *testing.T) {
	_, first := fixtureClientInfo(t)
	s := &consumerSession{}
	if !s.identify(first) {
		t.Fatal("first identify returned false")
	}
	if s.identify(clientInfo{DeviceID: "someone-else"}) {
		t.Error("second identify returned true")
	}
	if got := s.client(); got == nil || *got != first {
		t.Errorf("client = %+v, want %+v", got, first)
	}
}

func TestConsumerSession_IdentifySwapsCurrentSets(t *testing.T) {
	_, info := fixtureClientInfo(t)
	s := &consumerSession{}
	p := &atomic.Pointer[proxyIOSets]{}
	s.attach("DE", p)
	assertSets(t, p, proxyIOSetsFor("DE", nil))

	s.identify(info)
	assertSets(t, p, proxyIOSetsFor("DE", &info))
}

func TestConsumerSession_AttachAfterIdentifyIsIdentified(t *testing.T) {
	_, info := fixtureClientInfo(t)
	s := &consumerSession{}
	s.attach("DE", &atomic.Pointer[proxyIOSets]{})
	s.identify(info)

	p := &atomic.Pointer[proxyIOSets]{}
	s.attach("FR", p)
	assertSets(t, p, proxyIOSetsFor("FR", &info))
}

// Client info is bound to the consumer session, so a migration to another
// volunteer's WebSocket must hand back the session the first one built.
func TestCreateOrMigrate_KeepsSessionAcrossMigration(t *testing.T) {
	consumer, _ := startTestConsumer(t)
	t.Cleanup(func() { _ = consumer.Close() })

	cm := &connectionManager{
		connections:     map[string]*connectionRecord{},
		tlsConfig:       testClientTLS(),
		migrationWindow: 5 * time.Second,
		probeTimeout:    5 * time.Second,
	}
	csid := "test-csid-session"

	pconnA, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket pconnA: %v", err)
	}
	t.Cleanup(func() { _ = pconnA.Close() })
	pconnB, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket pconnB: %v", err)
	}
	t.Cleanup(func() { _ = pconnB.Close() })
	// Deferred calls run before every t.Cleanup, regardless of registration order.
	defer closeAllRecords(cm)

	setsA := &atomic.Pointer[proxyIOSets]{}
	_, _, sessionA, err := cm.createOrMigrate(csid, dialedPconn{PacketConn: pconnA, dst: consumer.LocalAddr()}, "DE", setsA)
	if err != nil {
		t.Fatalf("createOrMigrate path A: %v", err)
	}
	setsB := &atomic.Pointer[proxyIOSets]{}
	_, _, sessionB, err := cm.createOrMigrate(csid, dialedPconn{PacketConn: pconnB, dst: consumer.LocalAddr()}, "FR", setsB)
	if err != nil {
		t.Fatalf("createOrMigrate path B: %v", err)
	}
	if sessionA == nil {
		t.Fatal("createOrMigrate returned a nil session")
	}
	if sessionA != sessionB {
		t.Error("migration returned a different session")
	}

	// createOrMigrate attaches under the record lock, so the WebSocket
	// that migrated last is the one identify updates.
	_, info := fixtureClientInfo(t)
	sessionB.identify(info)
	assertSets(t, setsB, proxyIOSetsFor("FR", &info))
	assertSets(t, setsA, proxyIOSetsFor("DE", nil))
}
