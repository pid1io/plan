// Package mdns is a minimal multicast-DNS responder that answers A queries
// for one name (e.g. myapp.local) with this machine's LAN address, so other
// devices on the network can reach a locally running app by name. It shares
// port 5353 with any system responder (Avahi, Bonjour) via SO_REUSEADDR.
package mdns

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"time"
)

var group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

const (
	typeA   = 1
	typeANY = 255
	ttl     = 120
)

// Responder answers for one name.
type Responder struct {
	Name string // fully qualified, e.g. "myapp.local"
	IP   net.IP
	conn *net.UDPConn
}

// LANIP returns the IPv4 address used for outbound traffic, which is the one
// other devices on the LAN can reach. No packet is sent.
func LANIP() net.IP {
	c, err := net.Dial("udp4", "192.0.2.1:9") // TEST-NET-1, never routed
	if err == nil {
		defer c.Close()
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() {
			return a.IP.To4()
		}
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.To4()
		}
	}
	return nil
}

// Start joins the multicast group, announces the name and answers queries
// until Close.
func (r *Responder) Start() error {
	if r.IP == nil {
		return errors.New("no LAN IPv4 address found")
	}
	r.Name = strings.TrimSuffix(strings.ToLower(r.Name), ".")
	conn, err := net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		return err
	}
	r.conn = conn
	go func() { // RFC 6762 §8.3: announce at least twice, one second apart
		for i := 0; i < 3; i++ {
			_, _ = conn.WriteToUDP(r.Response(), group)
			time.Sleep(time.Second)
		}
	}()
	go r.serve()
	return nil
}

// Close stops the responder.
func (r *Responder) Close() error {
	if r.conn == nil {
		return nil
	}
	return r.conn.Close()
}

func (r *Responder) serve() {
	buf := make([]byte, 9000)
	for {
		n, from, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		unicast, ok := r.Wants(buf[:n])
		if !ok {
			continue
		}
		dst := group
		if unicast || from.Port != 5353 { // QU bit or legacy one-shot resolver: reply directly
			dst = from
		}
		_, _ = r.conn.WriteToUDP(r.Response(), dst)
	}
}

// Wants reports whether msg is a query asking for our A record, and whether
// the asker requested a unicast reply.
func (r *Responder) Wants(msg []byte) (unicast, ok bool) {
	if len(msg) < 12 {
		return false, false
	}
	flags := binary.BigEndian.Uint16(msg[2:])
	if flags&0x8000 != 0 { // a response, not a query
		return false, false
	}
	qd := int(binary.BigEndian.Uint16(msg[4:]))
	off := 12
	for i := 0; i < qd; i++ {
		name, next, err := readName(msg, off)
		if err != nil || next+4 > len(msg) {
			return false, false
		}
		qtype := binary.BigEndian.Uint16(msg[next:])
		qclass := binary.BigEndian.Uint16(msg[next+2:])
		off = next + 4
		if strings.EqualFold(name, r.Name) && (qtype == typeA || qtype == typeANY) && qclass&0x7fff == 1 {
			return qclass&0x8000 != 0, true
		}
	}
	return false, false
}

// Response builds an authoritative answer carrying our A record.
func (r *Responder) Response() []byte {
	msg := make([]byte, 12, 64)
	binary.BigEndian.PutUint16(msg[2:], 0x8400) // QR + AA
	binary.BigEndian.PutUint16(msg[6:], 1)      // one answer
	for _, label := range strings.Split(r.Name, ".") {
		msg = append(msg, byte(len(label)))
		msg = append(msg, label...)
	}
	msg = append(msg, 0)
	msg = binary.BigEndian.AppendUint16(msg, typeA)
	msg = binary.BigEndian.AppendUint16(msg, 0x8001) // IN + cache-flush: we own this name
	msg = binary.BigEndian.AppendUint32(msg, ttl)
	msg = binary.BigEndian.AppendUint16(msg, 4)
	return append(msg, r.IP.To4()...)
}

// readName decodes a (possibly compressed) DNS name starting at off and
// returns it with the offset just past it in the original message.
func readName(msg []byte, off int) (string, int, error) {
	var labels []string
	end := -1
	for jumps := 0; ; {
		if off >= len(msg) {
			return "", 0, errors.New("name past end")
		}
		l := int(msg[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return strings.Join(labels, "."), end, nil
		case l&0xc0 == 0xc0:
			if off+1 >= len(msg) {
				return "", 0, errors.New("bad pointer")
			}
			if end < 0 {
				end = off + 2
			}
			if jumps++; jumps > 16 {
				return "", 0, errors.New("pointer loop")
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3fff)
		default:
			if off+1+l > len(msg) {
				return "", 0, errors.New("label past end")
			}
			labels = append(labels, string(msg[off+1:off+1+l]))
			off += 1 + l
		}
	}
}
