// Package lanprobe — проверка «та же ли сеть за чужим адаптером»: TCP к testHost:testPort строго через указанный адаптер
// и SSH-рукопожатие ровно до получения ключа хоста (без авторизации), сравнение отпечатка с конфигом.
package lanprobe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Исходы пробы.
const (
	Same     = "same"     // ключ совпал с отпечатком из конфига
	Other    = "other"    // узел ответил, ключ другой
	NoAnswer = "noanswer" // нет ответа (соединение, рукопожатие, адаптер не выбран)
	Unknown  = "unknown"  // в конфиге нет отпечатков
)

// Timeout — общий срок пробы.
const Timeout = 3 * time.Second

// Iface — адаптер ПК, как его видит ОС.
type Iface struct {
	Name  string
	Index int
	Addrs []netip.Addr
}

// ListIfaces — адаптеры ПК (имена как у net.Interfaces: на Windows — понятное имя).
func ListIfaces() []Iface {
	nis, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []Iface
	for _, ni := range nis {
		f := Iface{Name: ni.Name, Index: ni.Index}
		if as, e := ni.Addrs(); e == nil {
			for _, a := range as {
				var ip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ad, ok := netip.AddrFromSlice(ip); ok {
					f.Addrs = append(f.Addrs, ad.Unmap())
				}
			}
		}
		out = append(out, f)
	}
	return out
}

// PickAdapter — выбор адаптера для пробы: по имени (без учёта регистра), только чужой (isOwn — наш TUN отвергается),
// нужен IPv4-адрес для привязки источника. Возвращает адаптер и адрес источника.
func PickAdapter(name string, ifaces []Iface, isOwn func(string) bool) (Iface, netip.Addr, error) {
	if isOwn != nil && isOwn(name) {
		return Iface{}, netip.Addr{}, errors.New("адаптер наш")
	}
	for _, f := range ifaces {
		if !strings.EqualFold(f.Name, name) {
			continue
		}
		if isOwn != nil && isOwn(f.Name) {
			return Iface{}, netip.Addr{}, errors.New("адаптер наш")
		}
		for _, a := range f.Addrs {
			if a.Is4() {
				return f, a, nil
			}
		}
		return Iface{}, netip.Addr{}, errors.New("у адаптера нет IPv4-адреса")
	}
	return Iface{}, netip.Addr{}, errors.New("адаптер не найден")
}

// Match — совпал ли отпечаток с одним из списка (SHA256:<base64>, регистр base64 важен, '=' не считается).
func Match(fp string, keys []string) bool {
	norm := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), "=") }
	fp = norm(fp)
	for _, k := range keys {
		if k = norm(k); k != "" && k == fp {
			return true
		}
	}
	return false
}

// Params — параметры пробы.
type Params struct {
	Host    string
	Port    int
	Keys    []string // testHostKeys
	Iface   Iface
	Src     netip.Addr // адрес источника на адаптере
	Timeout time.Duration
}

var errDone = errors.New("lanprobe: ключ получен")

// Probe — одна проба. Соединение всегда привязано к адаптеру; не получилось привязать — noanswer, наружу не уходит.
func Probe(ctx context.Context, p Params) string {
	if len(p.Keys) == 0 {
		return Unknown
	}
	if p.Timeout <= 0 {
		p.Timeout = Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	d := net.Dialer{
		LocalAddr: &net.TCPAddr{IP: p.Src.AsSlice()},
		Control:   bindControl(p.Iface),
	}
	addr := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	conn, err := d.DialContext(ctx, "tcp4", addr)
	if err != nil {
		return NoAnswer
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	var fp string
	cfg := &ssh.ClientConfig{
		User: "ra-probe",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			fp = ssh.FingerprintSHA256(key)
			return errDone
		},
		Timeout: p.Timeout,
	}
	c, _, _, _ := ssh.NewClientConn(conn, addr, cfg)
	if c != nil {
		c.Close()
	}
	if fp == "" {
		return NoAnswer
	}
	if Match(fp, p.Keys) {
		return Same
	}
	return Other
}

// Describe — текст для журнала.
func Describe(prefix, iface, result string) string {
	return fmt.Sprintf("%s %s %s", prefix, iface, result)
}
