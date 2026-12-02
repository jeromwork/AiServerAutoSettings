package api

import "testing"

func TestServerID(t *testing.T) {
	a := Server{Host: "Example.com", Port: 22, HostKey: "k1"}
	id := ServerID(a)
	if len(id) != 12 || id != ServerID(Server{Host: "example.COM", Port: 22, HostKey: "k1", User: "x"}) {
		t.Fatalf("нестабилен: %q", id)
	}
	for _, o := range []Server{{Host: "other.com", Port: 22, HostKey: "k1"}, {Host: "example.com", Port: 2222, HostKey: "k1"}, {Host: "example.com", Port: 22, HostKey: "k2"}} {
		if ServerID(o) == id {
			t.Fatalf("совпал для %+v", o)
		}
	}
	if ServerIDOf(nil) != "" || ServerIDOf(&Config{Servers: []Server{a}}) != id {
		t.Fatal("ServerIDOf")
	}
}
