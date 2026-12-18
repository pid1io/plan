package mdns

import (
	"encoding/binary"
	"net"
	"testing"
)

func query(names []string, qtype, qclass uint16) []byte {
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[4:], uint16(len(names)))
	for _, n := range names {
		for _, l := range splitDots(n) {
			msg = append(msg, byte(len(l)))
			msg = append(msg, l...)
		}
		msg = append(msg, 0)
		msg = binary.BigEndian.AppendUint16(msg, qtype)
		msg = binary.BigEndian.AppendUint16(msg, qclass)
	}
	return msg
}

func splitDots(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '.' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}

func TestWants(t *testing.T) {
	r := &Responder{Name: "myapp.local", IP: net.IPv4(192, 168, 1, 20)}
	if _, ok := r.Wants(query([]string{"other.local", "MyApp.local"}, typeA, 1)); !ok {
		t.Fatal("should answer A query (case-insensitive, second question)")
	}
	if u, ok := r.Wants(query([]string{"myapp.local"}, typeA, 0x8001)); !ok || !u {
		t.Fatal("should answer with unicast for QU bit")
	}
	if _, ok := r.Wants(query([]string{"myapp.local"}, 28, 1)); ok {
		t.Fatal("should not answer AAAA")
	}
	if _, ok := r.Wants(query([]string{"nope.local"}, typeA, 1)); ok {
		t.Fatal("should not answer other names")
	}
	resp := r.Response()
	if _, ok := r.Wants(resp); ok {
		t.Fatal("should ignore responses")
	}
}

func TestCompressedQuestion(t *testing.T) {
	r := &Responder{Name: "myapp.local", IP: net.IPv4(10, 0, 0, 2)}
	// Q1: "x.local"; Q2: "myapp" + pointer to "local" inside Q1.
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[4:], 2)
	msg = append(msg, 1, 'x')
	localOff := len(msg)
	msg = append(msg, 5, 'l', 'o', 'c', 'a', 'l', 0, 0, 1, 0, 1)
	msg = append(msg, 5, 'm', 'y', 'a', 'p', 'p', 0xc0, byte(localOff), 0, 1, 0, 1)
	if _, ok := r.Wants(msg); !ok {
		t.Fatal("should follow compression pointers")
	}
	// A pointer loop must not hang.
	loop := make([]byte, 12)
	binary.BigEndian.PutUint16(loop[4:], 1)
	loop = append(loop, 0xc0, 12)
	if _, ok := r.Wants(loop); ok {
		t.Fatal("loop should be rejected")
	}
}

func TestResponse(t *testing.T) {
	r := &Responder{Name: "myapp.local", IP: net.IPv4(192, 168, 1, 20)}
	msg := r.Response()
	name, off, err := readName(msg, 12)
	if err != nil || name != "myapp.local" {
		t.Fatalf("name %q %v", name, err)
	}
	if binary.BigEndian.Uint16(msg[off:]) != typeA || binary.BigEndian.Uint16(msg[off+2:]) != 0x8001 {
		t.Fatal("type/class")
	}
	if got := net.IP(msg[off+10 : off+14]); !got.Equal(r.IP) {
		t.Fatalf("ip %v", got)
	}
}
