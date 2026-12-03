package peer

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/grandcat/zeroconf"
)

// The service type this app advertises. It is a private type on the local
// domain: nothing else answers it, and a peer entry that is not a KiChat
// instance has nothing to offer a guest anyway.
const (
	serviceType = "_kichat._tcp"
	serviceName = "local."
)

// Discovered is one instance mDNS found. It is a hint, never a trust decision:
// multicast is unauthenticated, so the address is worth trying and the
// fingerprint is worth *comparing* on the two screens, and neither is worth
// believing on its own.
type Discovered struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Version string `json:"version"`
}

// Discover waits for one round of answers and returns what replied.
//
// A browse that finds nothing is not an error: multicast is blocked on plenty of
// VLANs and guest networks, which is why adding a peer by address exists and is
// not the fallback nobody can find.
func Discover(ctx context.Context, timeout time.Duration) []Discovered {
	resolver, err := zeroconf.NewResolver(nil)
	if err != nil {
		return nil
	}
	entries := make(chan *zeroconf.ServiceEntry, 8)
	browseCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	go func() {
		// Browse returns when the context ends, and closes the channel as it goes.
		_ = resolver.Browse(browseCtx, serviceType, serviceName, entries)
	}()

	// The answers are read here rather than in a second goroutine: collecting them
	// in one that outlived the deadline appended to this slice while the caller was
	// already reading it. The timer is the browse plus a short settle, so the last
	// answers are collected without holding a settings call open.
	settle := time.NewTimer(timeout + 250*time.Millisecond)
	defer settle.Stop()
	var found []Discovered
	for {
		select {
		case entry, ok := <-entries:
			if !ok {
				return found
			}
			address := firstAddress(entry)
			if address == "" {
				continue
			}
			item := Discovered{
				ID:      txtValue(entry, "id"),
				Name:    entry.Instance,
				Address: address,
				Version: txtValue(entry, "version"),
			}
			if item.ID != "" {
				// The instance name carries a suffix so two instances on one
				// machine stay distinguishable to mDNS; the name a person reads
				// is the TXT record's.
				if name := txtValue(entry, "name"); name != "" {
					item.Name = name
				}
			}
			found = append(found, item)
		case <-settle.C:
			return found
		}
	}
}

// startAdvertising registers this instance for as long as the listener runs.
// A failure is silent on purpose: sharing still works by address, and a switch
// that refuses to turn on because multicast is unavailable would be blaming the
// wrong thing.
func (s *Server) startAdvertising() {
	s.mu.Lock()
	port, name, id := s.port, s.opts.Name, s.opts.ID
	s.mu.Unlock()
	if port == 0 {
		return
	}
	instance := strings.TrimSpace(name)
	if instance == "" {
		instance = "KiChat"
	}
	// The suffix keeps two instances on one machine (the way a second window is
	// started for testing) from colliding in the mDNS cache; the human name is
	// carried in TXT.
	instance = fmt.Sprintf("%s-%s", instance, shortID(id))
	// No fingerprint in the TXT record: a browse is unauthenticated, so a value
	// read from it is worth nothing, and the one that is pinned comes from the
	// TLS handshake during pairing.
	server, err := zeroconf.Register(instance, serviceType, serviceName, port, []string{
		"id=" + id,
		"name=" + name,
		"version=" + s.opts.Version,
	}, nil)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.advertise = func() { server.Shutdown() }
	s.mu.Unlock()
}

func firstAddress(entry *zeroconf.ServiceEntry) string {
	if len(entry.AddrIPv4) == 0 {
		return ""
	}
	return fmt.Sprintf("%s:%d", entry.AddrIPv4[0].String(), entry.Port)
}

func txtValue(entry *zeroconf.ServiceEntry, key string) string {
	prefix := key + "="
	for _, line := range entry.Text {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	return ""
}

// shortID is the part of an identity that keeps an mDNS instance name unique
// without putting a UUID on screen.
func shortID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 8 {
		return id[:8]
	}
	if id == "" {
		return strconv.FormatInt(time.Now().UnixNano()%1e6, 10)
	}
	return id
}
