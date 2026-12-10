package egress

import (
	"sync"
	"sync/atomic"
)

// consumerSession is the egress's state for one consumer session ID. It
// lives on the connectionRecord, so it outlasts any one WebSocket: a
// consumer that migrates to another volunteer keeps what it told us.
type consumerSession struct {
	mx      sync.Mutex
	info    *clientInfo
	donorCC string
	// sets is the proxy.io attribute sets of the WebSocket currently
	// carrying this session. identify rewrites it so the next byte on
	// that WebSocket is recorded with the client's attributes.
	sets *atomic.Pointer[proxyIOSets]
}

// attach points the session at the WebSocket now carrying it, and builds
// that WebSocket's sets from its volunteer's country and whatever the
// client has already said. nil sets (tests) leave the session as it is.
func (s *consumerSession) attach(donorCC string, sets *atomic.Pointer[proxyIOSets]) {
	if sets == nil {
		return
	}
	s.mx.Lock()
	defer s.mx.Unlock()
	s.donorCC = donorCC
	s.sets = sets
	sets.Store(proxyIOSetsFor(donorCC, s.info))
}

// identify binds info to the session. The first stream to authenticate
// wins; later calls change nothing and return false.
func (s *consumerSession) identify(info clientInfo) bool {
	s.mx.Lock()
	defer s.mx.Unlock()
	if s.info != nil {
		return false
	}
	s.info = &info
	if s.sets != nil {
		s.sets.Store(proxyIOSetsFor(s.donorCC, s.info))
	}
	return true
}

// client returns the info the session was identified with, or nil.
func (s *consumerSession) client() *clientInfo {
	s.mx.Lock()
	defer s.mx.Unlock()
	return s.info
}
