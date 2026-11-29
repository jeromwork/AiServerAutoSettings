package lanprobe

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func signer(t *testing.T) ssh.Signer {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// serve — тестовый SSH-сервер на 127.0.0.1 (без авторизации: всё отклоняет).
func serve(t *testing.T, s ssh.Signer) int {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cfg := &ssh.ServerConfig{NoClientAuth: false, PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, ssh.ErrNoAuth }}
	cfg.AddHostKey(s)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if sc, _, _, err := ssh.NewServerConn(c, cfg); err == nil {
					sc.Close()
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func lo(t *testing.T) (Iface, netip.Addr) {
	f, a, err := PickAdapter("lo", ListIfaces(), nil)
	if err != nil {
		f, a, err = PickAdapter("lo0", ListIfaces(), nil)
	}
	if err != nil {
		t.Skip("нет loopback-адаптера: " + err.Error())
	}
	return f, a
}

func TestProbeSameOtherNoAnswerUnknown(t *testing.T) {
	good, bad := signer(t), signer(t)
	port := serve(t, good)
	f, src := lo(t)
	fp := ssh.FingerprintSHA256(good.PublicKey())
	base := Params{Host: "127.0.0.1", Port: port, Iface: f, Src: src, Timeout: 2 * time.Second}
	ctx := context.Background()

	p := base
	p.Keys = []string{"SHA256:xxx", fp}
	if r := Probe(ctx, p); r != Same {
		t.Fatalf("same: %s", r)
	}
	p.Keys = []string{ssh.FingerprintSHA256(bad.PublicKey())}
	if r := Probe(ctx, p); r != Other {
		t.Fatalf("other: %s", r)
	}
	// порт без слушателя
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	dead := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	p.Port = dead
	if r := Probe(ctx, p); r != NoAnswer {
		t.Fatalf("noanswer closed: %s", r)
	}
	// слушатель, не говорящий по SSH: молчит
	mute, _ := net.Listen("tcp4", "127.0.0.1:0")
	defer mute.Close()
	go func() {
		for {
			c, err := mute.Accept()
			if err != nil {
				return
			}
			_ = c
		}
	}()
	p.Port = mute.Addr().(*net.TCPAddr).Port
	p.Timeout = 500 * time.Millisecond
	if r := Probe(ctx, p); r != NoAnswer {
		t.Fatalf("noanswer mute: %s", r)
	}
	p.Keys = nil
	if r := Probe(ctx, p); r != Unknown {
		t.Fatalf("unknown: %s", r)
	}
}

func TestProbeBindsToAdapterAddress(t *testing.T) {
	// источник — адрес выбранного адаптера: сервер видит именно его
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			seen <- c.RemoteAddr().(*net.TCPAddr).IP.String()
			c.Close()
		}
	}()
	f, src := lo(t)
	Probe(context.Background(), Params{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Keys: []string{"SHA256:a"}, Iface: f, Src: src, Timeout: time.Second})
	if got := <-seen; got != src.String() {
		t.Fatalf("источник %s, ждали %s", got, src)
	}
}

func TestPickAdapter(t *testing.T) {
	ifs := []Iface{
		{Name: "ra3-lan", Index: 5, Addrs: []netip.Addr{netip.MustParseAddr("172.19.0.1")}},
		{Name: "Ethernet 2", Index: 7, Addrs: []netip.Addr{netip.MustParseAddr("fe80::1"), netip.MustParseAddr("192.168.88.50")}},
		{Name: "NoV4", Index: 9, Addrs: []netip.Addr{netip.MustParseAddr("fe80::2")}},
	}
	own := func(n string) bool { return strings.HasPrefix(strings.ToLower(n), "ra3-") }
	f, a, err := PickAdapter("ethernet 2", ifs, own)
	if err != nil || f.Index != 7 || a.String() != "192.168.88.50" {
		t.Fatalf("%v %v %v", f, a, err)
	}
	if _, _, err := PickAdapter("ra3-lan", ifs, own); err == nil {
		t.Fatal("наш TUN выбран")
	}
	if _, _, err := PickAdapter("NoV4", ifs, own); err == nil {
		t.Fatal("без IPv4")
	}
	if _, _, err := PickAdapter("нет", ifs, own); err == nil {
		t.Fatal("не найден")
	}
}

func TestMatch(t *testing.T) {
	if !Match("SHA256:abc", []string{" SHA256:abc= "}) || Match("SHA256:abc", []string{"SHA256:abd", ""}) {
		t.Fatal("match")
	}
}
